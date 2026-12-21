package handler

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hapiy/hapiy/internal/service"
)

const modelsDevURL = "https://models.dev/api.json"
const modelsDevCacheTTL = 24 * time.Hour

// modelsDevMirrorURLs 是官方源不可达时的回退源：GitHub 上每日同步 api.json 的
// 快照仓库（JochenYang/models.dev），经 jsDelivr 与 gh-proxy 两个国内可直连的
// 镜像取，北京实测 7MB 约 3–4s。上游数据最多滞后一天。
var modelsDevMirrorURLs = []string{
	"https://cdn.jsdelivr.net/gh/JochenYang/models.dev@main/api.json",
	"https://gh-proxy.com/https://raw.githubusercontent.com/JochenYang/models.dev/main/api.json",
}

// modelsDevURLs 返回按顺序尝试的源：HAPIY_MODELS_DEV_URL（逗号分隔）优先，
// 未设置时官方源在前、GitHub 镜像兜底。
func modelsDevURLs() []string {
	if raw := strings.TrimSpace(os.Getenv("HAPIY_MODELS_DEV_URL")); raw != "" {
		var out []string
		for _, part := range strings.Split(raw, ",") {
			if part = strings.TrimSpace(part); part != "" {
				out = append(out, part)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return append([]string{modelsDevURL}, modelsDevMirrorURLs...)
}

// modelsDevFetchTimeout 与 modelsDevRetryAfter 决定离线时最坏等待：models.dev
// 不可达（离线、被墙、代理黑洞）会一直挂到超时；超时后记下失败时间，
// modelsDevRetryAfter 内的调用直接复用同一个错误，不再各等一轮。
// 每轮并发拉官方与全部镜像、10s 超时；官方有结果优先用官方，官方失败/超时
// 用镜像已拿到的结果；一轮都没拿到再开下一轮，两轮（20s）都失败才报错。
const modelsDevFetchTimeout = 10 * time.Second
const modelsDevFetchAttempts = 2
const modelsDevRetryAfter = 30 * time.Second

type modelsDevModel struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	ProviderID    string   `json:"provider_id"`
	ProviderName  string   `json:"provider_name"`
	InputPrice    float64  `json:"input_price"`
	OutputPrice   float64  `json:"output_price"`
	CacheWriteP   float64  `json:"cache_write_price"`
	CacheReadP    float64  `json:"cache_read_price"`
	ContextLength int      `json:"context_length"`
	MaxOutput     int      `json:"max_output"`
	InputTypes    []string `json:"input_types"`
	OutputTypes   []string `json:"output_types"`
	Reasoning     bool     `json:"reasoning"`
	// EffortLevels 是该模型支持的思考档位枚举（models.dev
	// reasoning_options 里 type=effort 的 values），如
	// none/low/medium/high/xhigh。toggle / budget_tokens 型选项不产生档位。
	EffortLevels []string `json:"effort_levels"`
}

type modelsDevSnapshot struct {
	models    []modelsDevModel
	fetchedAt time.Time
}

// modelsDevProxy holds a cached, single-flight snapshot of models.dev.
type modelsDevProxy struct {
	mu       sync.Mutex
	cached   *modelsDevSnapshot
	inflight *modelsDevFetch
	failedAt time.Time
	failure  error
}

type modelsDevFetch struct {
	done   chan struct{}
	models []modelsDevModel
	err    error
}

var modelsDev = &modelsDevProxy{}

// load returns the snapshot, fetching it when the cache is cold or expired.
// Concurrent callers share one fetch (a single 20s timeout, not one per
// caller), and a failure is remembered for modelsDevRetryAfter so a dead
// network costs one timeout instead of stalling every request that asks.
func (p *modelsDevProxy) load() ([]modelsDevModel, error) {
	p.mu.Lock()
	if p.cached != nil && time.Since(p.cached.fetchedAt) < modelsDevCacheTTL {
		snapshot := p.cached
		p.mu.Unlock()
		return snapshot.models, nil
	}
	if p.inflight != nil {
		fetch := p.inflight
		p.mu.Unlock()
		<-fetch.done
		return fetch.models, fetch.err
	}
	if p.failure != nil && time.Since(p.failedAt) < modelsDevRetryAfter {
		err := p.failure
		// 有旧快照时宁可给旧数据：一次网络抖动不该挡住整页。
		if p.cached != nil {
			snapshot := p.cached
			p.mu.Unlock()
			return snapshot.models, nil
		}
		p.mu.Unlock()
		return nil, err
	}
	fetch := &modelsDevFetch{done: make(chan struct{})}
	p.inflight = fetch
	p.mu.Unlock()

	models, err := fetchModelsDev()

	p.mu.Lock()
	p.inflight = nil
	if err != nil {
		p.failedAt = time.Now()
		p.failure = err
		// 有旧快照就先用旧数据：一次拉取失败不该把整页打成空。
		if p.cached != nil {
			models, err = p.cached.models, nil
		}
	} else {
		p.cached = &modelsDevSnapshot{models: models, fetchedAt: time.Now()}
		p.failedAt = time.Time{}
		p.failure = nil
	}
	fetch.models, fetch.err = models, err
	p.mu.Unlock()
	close(fetch.done)
	return models, err
}

// peek returns the cached snapshot without waiting on the network. Stale data
// is still useful for config generation, so age is ignored here; nil means
// "never loaded". A cold cache kicks one background fetch (load collapses
// concurrent calls) so the next caller sees data.
func (p *modelsDevProxy) peek() []modelsDevModel {
	p.mu.Lock()
	cached := p.cached
	cooling := p.failure != nil && time.Since(p.failedAt) < modelsDevRetryAfter
	fetching := p.inflight != nil
	p.mu.Unlock()
	if cached != nil {
		return cached.models
	}
	if !cooling && !fetching {
		go func() { _, _ = p.load() }()
	}
	return nil
}

func fetchModelsDev() ([]modelsDevModel, error) {
	urls := modelsDevURLs()
	var lastErr error
	for attempt := 0; attempt < modelsDevFetchAttempts; attempt++ {
		models, err := fetchModelsDevRound(urls)
		if err == nil {
			return models, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

type modelsDevResult struct {
	index  int
	models []modelsDevModel
	err    error
}

// fetchModelsDevRound 在 modelsDevFetchTimeout 内并发拉取所有源：urls[0] 是官方，
// 其余是镜像。官方拿到立即采用；官方失败/超时则用镜像里已成功的结果；都没有则报错。
func fetchModelsDevRound(urls []string) ([]modelsDevModel, error) {
	ctx, cancel := context.WithTimeout(context.Background(), modelsDevFetchTimeout)
	defer cancel()

	results := make(chan modelsDevResult, len(urls))
	for i, u := range urls {
		go func(i int, u string) {
			models, err := fetchModelsDevOnce(ctx, u)
			results <- modelsDevResult{index: i, models: models, err: err}
		}(i, u)
	}

	officialDone := false
	var officialErr error
	var mirrorModels []modelsDevModel
	mirrorReady := false
	pending := len(urls)
	lastErr := error(nil)
	for pending > 0 {
		select {
		case r := <-results:
			pending--
			switch {
			case r.index == 0:
				officialDone = true
				if r.err == nil {
					return r.models, nil
				}
				officialErr = r.err
				lastErr = r.err
			case r.err == nil && !mirrorReady:
				mirrorReady = true
				mirrorModels = r.models
			case r.err != nil:
				lastErr = r.err
			}
			if officialDone && mirrorReady {
				return mirrorModels, nil
			}
		case <-ctx.Done():
			if mirrorReady {
				return mirrorModels, nil
			}
			if officialErr != nil {
				return nil, officialErr
			}
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, ctx.Err()
		}
	}
	if mirrorReady {
		return mirrorModels, nil
	}
	if officialErr != nil {
		return nil, officialErr
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, ctx.Err()
}

func fetchModelsDevOnce(ctx context.Context, url string) ([]modelsDevModel, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")

	resp, err := service.DefaultClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, errUpstream{code: resp.StatusCode}
	}

	var raw map[string]struct {
		Name   string `json:"name"`
		Models map[string]struct {
			Name string `json:"name"`
			Cost *struct {
				Input     float64 `json:"input"`
				Output    float64 `json:"output"`
				CacheWrit float64 `json:"cache_write"`
				CacheRead float64 `json:"cache_read"`
			} `json:"cost"`
			Limit *struct {
				Context int `json:"context"`
				Output  int `json:"output"`
			} `json:"limit"`
			Modalities *struct {
				Input  []string `json:"input"`
				Output []string `json:"output"`
			} `json:"modalities"`
			Reasoning bool `json:"reasoning"`
			// reasoning_options: [{"type":"toggle"}, {"type":"effort","values":[...]},
			// {"type":"budget_tokens","min":...}] — 只有 effort 型才给出档位枚举。
			ReasoningOptions []struct {
				Type   string   `json:"type"`
				Values []string `json:"values"`
			} `json:"reasoning_options"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, err
	}

	models := make([]modelsDevModel, 0, 4096)
	for providerID, provider := range raw {
		providerName := provider.Name
		if providerName == "" {
			providerName = providerID
		}
		for modelID, model := range provider.Models {
			var input, output, cacheWrite, cacheRead float64
			if model.Cost != nil {
				input = model.Cost.Input
				output = model.Cost.Output
				cacheWrite = model.Cost.CacheWrit
				cacheRead = model.Cost.CacheRead
			}
			var contextLength, maxOutput int
			if model.Limit != nil {
				contextLength = model.Limit.Context
				maxOutput = model.Limit.Output
			}
			name := model.Name
			if name == "" {
				name = modelID
			}
			models = append(models, modelsDevModel{
				ID:            modelID,
				Name:          name,
				ProviderID:    providerID,
				ProviderName:  providerName,
				InputPrice:    input,
				OutputPrice:   output,
				CacheWriteP:   cacheWrite,
				CacheReadP:    cacheRead,
				ContextLength: contextLength,
				MaxOutput:     maxOutput,
				InputTypes:    model.Modalities.Input,
				OutputTypes:   model.Modalities.Output,
				Reasoning:     model.Reasoning,
				EffortLevels:  effortLevels(model.ReasoningOptions),
			})
		}
	}

	return models, nil
}

// effortLevels extracts the effort-enum values from a model's
// reasoning_options (the "思考档位" list a model supports). toggle /
// budget_tokens options carry no levels and are ignored.
func effortLevels(opts []struct {
	Type   string   `json:"type"`
	Values []string `json:"values"`
}) []string {
	var out []string
	for _, o := range opts {
		if o.Type == "effort" && len(o.Values) > 0 {
			out = append(out, o.Values...)
		}
	}
	return out
}

type errUpstream struct{ code int }

func (e errUpstream) Error() string {
	return "upstream status " + itoa(e.code)
}

func itoa(v int) string {
	const digits = "0123456789"
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = digits[v%10]
		v /= 10
	}
	return string(buf[i:])
}

// normalizeModelsDevKey 去掉连字符与空白后的模型名，用于宽松匹配
// （与前端 normalizeModelKey 保持一致：用户可能输入 "GLM5.3" 或
// "Kimi K3"，而 models.dev 发布为 "glm-5.3" / "Kimi K3"）。
func normalizeModelsDevKey(v string) string {
	return strings.NewReplacer("-", "", " ", "").Replace(v)
}

// findModelsDevRow returns the models.dev row whose model name matches
// modelValue (id / name, case-insensitive, falling back to a fully
// qualified id whose trailing segment equals modelValue, and to the
// hyphen/space-stripped forms) AND whose provider equals supplierName
// (case-insensitive).
func findModelsDevRow(models []modelsDevModel, modelValue, supplierName string) (modelsDevModel, bool) {
	needle := strings.ToLower(strings.TrimSpace(modelValue))
	supplier := strings.ToLower(strings.TrimSpace(supplierName))
	if needle == "" || supplier == "" {
		return modelsDevModel{}, false
	}
	nneedle := normalizeModelsDevKey(needle)
	for _, m := range models {
		if strings.ToLower(m.ProviderName) != supplier {
			continue
		}
		id := strings.ToLower(m.ID)
		name := strings.ToLower(m.Name)
		if id == needle || name == needle || strings.HasSuffix(id, "/"+needle) {
			return m, true
		}
		if nneedle != "" {
			nid := normalizeModelsDevKey(id)
			nname := normalizeModelsDevKey(name)
			if nid == nneedle || nname == nneedle || strings.HasSuffix(nid, "/"+nneedle) {
				return m, true
			}
		}
	}
	return modelsDevModel{}, false
}

func ModelsDevList() gin.HandlerFunc {
	return func(c *gin.Context) {
		models, err := modelsDev.load()
		if err != nil {
			respondError(c, http.StatusBadGateway, "MODELS_DEV_FETCH_FAILED", "获取 models.dev 数据失败，请稍后重试")
			return
		}
		c.JSON(http.StatusOK, gin.H{"data": models})
	}
}

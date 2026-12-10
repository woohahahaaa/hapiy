package handler

// 平铺模型结构的托管同步（WorkBuddy 等：json_paths.provider 留空）。
//
// provider 结构的托管块按「块名」认领（块名 = 行名 + 分组后缀）；平铺结构
// 没有块，条目只能是文件里的一条条模型，因此归属写在条目自身的 vendor
// 字段里（flatManagedMarkerField = blockName）。同步 = 重写本行认领的全部
// 条目（旧名残留、被删模型、改分组都会收敛），用户自己的条目不动。

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/hapiy/hapiy/internal/model"
	"gorm.io/gorm"
)

// flatManagedMarkerField 是平铺条目承载归属标记的字段。WorkBuddy 的 vendor
// 是可选显示字段（厂商标识，UI 上显示在模型旁），写它不影响请求语义，因此
// 用它承载分组块名；条目归属靠标记而不是条目顺序，用户手写的条目只要
// vendor 不是托管块名就永远不被碰。
const flatManagedMarkerField = "vendor"

// flatEntry 是平铺容器里的一条模型条目：id 用于比对与生成，Cfg 是条目原文。
type flatEntry struct {
	ID  string
	Cfg map[string]any
}

// flatModelPathSegments 把规则的 model 路径拆成段；空 / "@this" = 文件根
// （裸数组文件的容器就是根）。
func flatModelPathSegments(modelPath string) []string {
	trimmed := strings.TrimSpace(modelPath)
	if trimmed == "" || trimmed == "@this" {
		return nil
	}
	segs := strings.Split(trimmed, ".")
	out := make([]string, 0, len(segs))
	for _, s := range segs {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// flatDoc 是解析后的平铺文档：整份 JSON 根 + 容器位置，用于「读出条目、
// 重写条目、按原形状序列化回去」（裸数组 vs {models:[…]} 都保持原样）。
type flatDoc struct {
	root            any
	segs            []string
	containerIsRoot bool
}

// parseFlatDoc 解析整份文件并定位模型容器。路径未命中而根是数组时，容器
// 就是根数组（WorkBuddy 当前版本直接写顶层数组，没有 models 包裹层）。
// YAML 文件不走这里（平铺写入目前只支持 JSON）。
func parseFlatDoc(content, modelPath string) (*flatDoc, error) {
	var root any
	if err := json.Unmarshal([]byte(stripJSON5Comments(content)), &root); err != nil {
		return nil, fmt.Errorf("解析配置失败: %w", err)
	}
	segs := flatModelPathSegments(modelPath)
	var cur any = root
	for _, seg := range segs {
		obj, ok := cur.(map[string]any)
		if !ok {
			cur = nil
			break
		}
		cur = obj[seg]
	}
	if cur == nil {
		if _, ok := root.([]any); ok {
			return &flatDoc{root: root, containerIsRoot: true}, nil
		}
		return nil, fmt.Errorf("模型路径 %q 在配置文件中未命中", modelPath)
	}
	switch cur.(type) {
	case []any, map[string]any:
	default:
		return nil, fmt.Errorf("模型路径 %q 必须解析为模型数组或对象", modelPath)
	}
	return &flatDoc{root: root, segs: segs}, nil
}

// container returns the current container value (array or object map).
func (d *flatDoc) container() any {
	if d.containerIsRoot || len(d.segs) == 0 {
		return d.root
	}
	cur := d.root
	for _, seg := range d.segs {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = obj[seg]
	}
	return cur
}

// entries lists the container's model entries. Arrays keep their order；
// object maps are keyed by model id. 非对象的条目（数组里混进字符串等）
// 报错，避免同步时把不认识的条目悄悄丢掉。
func (d *flatDoc) entries() ([]flatEntry, error) {
	switch c := d.container().(type) {
	case nil:
		return nil, nil
	case []any:
		out := make([]flatEntry, 0, len(c))
		for i, item := range c {
			cfg, ok := item.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("模型容器第 %d 项不是对象", i+1)
			}
			out = append(out, flatEntry{ID: flatEntryID(cfg, i), Cfg: cfg})
		}
		return out, nil
	case map[string]any:
		keys := make([]string, 0, len(c))
		for k := range c {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make([]flatEntry, 0, len(keys))
		for _, k := range keys {
			cfg, ok := c[k].(map[string]any)
			if !ok {
				return nil, fmt.Errorf("模型容器键 %q 不是对象", k)
			}
			out = append(out, flatEntry{ID: k, Cfg: cfg})
		}
		return out, nil
	}
	return nil, fmt.Errorf("模型容器必须是模型数组或对象")
}

// replace writes the entries back into the container, keeping the file's
// original shape (bare array / array at the path / object map at the path).
func (d *flatDoc) replace(entries []flatEntry) {
	wasObject := false
	if _, ok := d.container().(map[string]any); ok {
		wasObject = true
	}
	var next any
	if wasObject {
		m := make(map[string]any, len(entries))
		for _, e := range entries {
			// 对象容器的键就是身份：用解析出来的 e.ID（对象形状下来自键名）
			// 写回，避免条目里恰好带 id 字段时把键改名。
			m[e.ID] = e.Cfg
		}
		next = m
	} else {
		list := make([]any, 0, len(entries))
		for _, e := range entries {
			list = append(list, e.Cfg)
		}
		next = list
	}
	if d.containerIsRoot || len(d.segs) == 0 {
		d.root = next
		return
	}
	cur := d.root
	for i := 0; i < len(d.segs)-1; i++ {
		obj, ok := cur.(map[string]any)
		if !ok {
			return
		}
		child, ok := obj[d.segs[i]].(map[string]any)
		if !ok {
			child = map[string]any{}
			obj[d.segs[i]] = child
		}
		cur = child
	}
	if obj, ok := cur.(map[string]any); ok {
		obj[d.segs[len(d.segs)-1]] = next
	}
}

// text serializes the document back (compact marshal → prettify，键序按
// encoding/json 的字典序，多次同步产出逐字节一致）。
func (d *flatDoc) text() (string, error) {
	raw, err := json.Marshal(d.root)
	if err != nil {
		return "", err
	}
	return prettifyJSON(string(raw))
}

// flatEntryID resolves an array item's identity: id, else name, else index.
func flatEntryID(cfg map[string]any, index int) string {
	if v, ok := cfg["id"].(string); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	if v, ok := cfg["name"].(string); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return fmt.Sprintf("%d", index)
}

// flatEntryMarker reads the ownership marker of one entry.
func flatEntryMarker(e flatEntry) string {
	v, _ := e.Cfg[flatManagedMarkerField].(string)
	return strings.TrimSpace(v)
}

// buildFlatGeneratedEntries 为一个分组生成平铺模型条目：每个模型一条，含
// id / name、归属标记（vendor = 块名）与访问字段 —— url（系统 BaseURL +
// endpoint；规则没有声明 SDK 驱动字段时）与 apiKey（托管弹窗选的令牌）。
// url / apiKey 的字段名从规则的模型级推荐表里解析（WorkBuddy 的 url /
// apiKey），生成结果与 deriveManagedFlatProvider 的比对同源。
func buildFlatGeneratedEntries(rule model.AgentTypeRule, group model.ManagedAgentGroup, members []model.Provider, apiKey, basePrefix, blockName string, mdModels []modelsDevModel) []flatEntry {
	recs, _ := rule.GetRecommendations()
	protocols, _ := rule.GetProtocols()
	mif, _ := rule.GetModelInfoFields()
	protocol := matchProtocolByEndpoint(group.Endpoint, protocols)
	modelRecs := recsForScope(recs, "model")
	if protocol != nil {
		modelRecs = append(modelRecs, recsForScope(protocol.Recommendations, "model")...)
	}
	urlField := endpointFieldFor(protocol, modelRecs)
	keyField := apiKeyFieldFor(modelRecs)
	names := uniqueSorted(membersModelNamesForEndpoint(members, group.Endpoint, protocols))
	out := make([]flatEntry, 0, len(names))
	for _, name := range names {
		cfg := buildOneModelCfg(name, modelRecs, group, mif, mdModels)
		if _, ok := cfg["id"]; !ok {
			cfg["id"] = name
		}
		if _, ok := cfg["name"]; !ok {
			cfg["name"] = name
		}
		cfg[flatManagedMarkerField] = blockName
		if urlField != "" {
			url := strings.TrimSuffix(basePrefix, "/")
			if !ruleAppendsPathItself(modelRecs) {
				url += normalizeEndpoint(group.Endpoint)
			}
			_ = setDottedValue(cfg, urlField, url)
		}
		if keyField != "" && strings.TrimSpace(apiKey) != "" {
			_ = setDottedValue(cfg, keyField, strings.TrimSpace(apiKey))
		}
		out = append(out, flatEntry{ID: flatEntryID(cfg, len(out)), Cfg: cfg})
	}
	return out
}

// flatOwnedNames 返回本托管行写过的条目标记集合：当前分组块名 ∪
// synced_blocks 历史（改名 / 删分组 / 版本回滚后的旧标记）∪ 根名形态
// （见 flatMarkerOwned）。别的托管行认领的名字不碰。
func flatOwnedNames(m model.ManagedAgentProvider, current map[string]bool, claimsElsewhere map[string]bool) map[string]bool {
	owned := make(map[string]bool, len(current)+8)
	add := func(n string) {
		n = strings.TrimSpace(n)
		if n == "" || claimsElsewhere[n] || owned[n] {
			return
		}
		owned[n] = true
	}
	for n := range current {
		add(n)
	}
	if history, err := m.GetSyncedBlocks(); err == nil {
		for _, n := range history {
			add(n)
		}
	}
	return owned
}

// flatMarkerOwned 判定一条目的标记是否属于本托管行：命中 owned（当前块名
// 或历史块名），或呈根名形态（行名 / 行名_… / 行名-…，改名等残留）。
func flatMarkerOwned(marker string, m model.ManagedAgentProvider, owned map[string]bool, claimsElsewhere map[string]bool) bool {
	marker = strings.TrimSpace(marker)
	if marker == "" || claimsElsewhere[marker] {
		return false
	}
	return owned[marker] || managedBlockPrefixMatches(strings.TrimSpace(m.Name), marker)
}

// mergeGroupsByEndpointSuffix 合并「endpoint 与命名后缀都相同」的分组
// （文件侧写入用：同块名 → 同一块；不同后缀保持独立）。
func mergeGroupsByEndpointSuffix(groups []model.ManagedAgentGroup) map[string]model.ManagedAgentGroup {
	merged := make(map[string]model.ManagedAgentGroup, len(groups))
	for _, g := range groups {
		key := g.Endpoint + "\x00" + strings.TrimSpace(g.Suffix)
		if cur, ok := merged[key]; ok {
			cur.ProviderIDs = uniqueSorted(append(cur.ProviderIDs, g.ProviderIDs...))
			if cur.ModelSources == nil {
				cur.ModelSources = map[string]string{}
			}
			for k, v := range g.ModelSources {
				cur.ModelSources[k] = v
			}
			merged[key] = cur
			continue
		}
		merged[key] = g
	}
	return merged
}

// mergeGroupsByRuleKey 合并命中同一规则 + 同一后缀的存量分组（视图用：文件
// 里本来就合成一个块名的分组显示成一行）。没命中规则的 endpoint 保持独立。
func mergeGroupsByRuleKey(groups []model.ManagedAgentGroup, protocols []model.AgentProtocol) []model.ManagedAgentGroup {
	type mergedGroup struct {
		endpoint string
		suffix   string
		ids      []string
		sources  map[string]string
	}
	var merged []*mergedGroup
	byKey := make(map[string]*mergedGroup, len(groups))
	for _, stored := range groups {
		key := ruleKey(stored.Endpoint, protocols) + "\x00" + strings.TrimSpace(stored.Suffix)
		cur, ok := byKey[key]
		if !ok {
			cur = &mergedGroup{endpoint: stored.Endpoint, suffix: stored.Suffix, sources: map[string]string{}}
			byKey[key] = cur
			merged = append(merged, cur)
		}
		cur.ids = uniqueSorted(append(cur.ids, stored.ProviderIDs...))
		for modelID, source := range stored.ModelSources {
			cur.sources[modelID] = source
		}
	}
	out := make([]model.ManagedAgentGroup, 0, len(merged))
	for _, mg := range merged {
		out = append(out, model.ManagedAgentGroup{
			Endpoint:     mg.endpoint,
			Suffix:       mg.suffix,
			ProviderIDs:  mg.ids,
			ModelSources: mg.sources,
		})
	}
	return out
}

// membersOfGroup resolves a group's live members (shared by the flat read /
// write paths; mirrored from the provider path's closure). legacyFallback is
// the row's live providers, only supplied when the row has a single group.
func membersOfGroup(live map[string][]model.Provider, byID map[string]model.Provider, protocols []model.AgentProtocol, g model.ManagedAgentGroup, legacyFallback []model.Provider) []model.Provider {
	return groupMembers(g, live, byID, protocols, legacyFallback)
}

// persistFlatManagedContent caches the synced text on the row and records a
// version (the provider path does the same inline).
func persistFlatManagedContent(db *gorm.DB, row *model.AgentConfigFile, formatted string) error {
	if err := db.Model(row).Update("content", formatted).Error; err != nil {
		return err
	}
	recordAgentConfigVersion(db, row.ID, formatted)
	return nil
}

// recordFlatSyncedBlocks extends the row's synced-block history with the
// current names (历史只增不减，见 rebuildManagedBlocks).
func recordFlatSyncedBlocks(db *gorm.DB, m *model.ManagedAgentProvider, current map[string]bool) {
	names := make([]string, 0, len(current)+8)
	seen := make(map[string]bool, len(current)+8)
	add := func(n string) {
		if n == "" || seen[n] {
			return
		}
		seen[n] = true
		names = append(names, n)
	}
	if previous, err := m.GetSyncedBlocks(); err == nil {
		for _, old := range previous {
			add(old)
		}
	}
	for n := range current {
		add(n)
	}
	sort.Strings(names)
	if namesJSON, err := json.Marshal(names); err == nil {
		_ = db.Model(m).Update("synced_blocks", string(namesJSON)).Error
	}
}

// rebuildManagedFlatBlocks regenerates every managed group's flat model
// entries: entries the row owns (current names ∪ history ∪ root-name shape,
// minus other rows' claims) are dropped and re-written from the rule, user
// entries stay untouched. Returns the new content and the field count.
func rebuildManagedFlatBlocks(c *gin.Context, db *gorm.DB, row *model.AgentConfigFile, m *model.ManagedAgentProvider, key []byte, rule model.AgentTypeRule, jpaths model.AgentJsonPaths) (string, int, error) {
	if isYAMLConfigPath(row.Path) {
		return "", 0, errors.New("平铺模型结构暂不支持 YAML 配置文件")
	}
	content, err := readAgentConfigFileContent(row, key)
	if err != nil {
		return "", 0, fmt.Errorf("读取失败: %w", err)
	}
	doc, err := parseFlatDoc(content, jpaths.Model)
	if err != nil {
		return "", 0, err
	}
	groups, err := m.GetGroups()
	if err != nil {
		return "", 0, err
	}
	liveProviders, err := loadLiveProviders(db)
	if err != nil {
		return "", 0, err
	}
	ids, _ := m.GetProviderIDs()
	protocols, _ := rule.GetProtocols()
	live, _ := liveProvision(ids, liveProviders)
	byID := make(map[string]model.Provider, len(liveProviders))
	for _, p := range liveProviders {
		byID[p.ID] = p
	}
	groupsByKey := mergeGroupsByEndpointSuffix(groups)
	// 单分组的存量行：分组没记自己的 provider_ids 时，成员退回该行的全部在线
	// 供应商（供应商端点一改，分组就不再被误判成没有成员）。
	var legacyFallback []model.Provider
	if len(groupsByKey) == 1 {
		legacyFallback = providersByIDs(ids, byID)
	}
	basePrefix := managedBasePrefix(c, db, *m) + managedSourceMarkSuffix(*m) + managedHostSuffix(*m)
	// currentNames 只收「本轮真的会写出条目」的分组（与 provider 模式一致）。
	current := make(map[string]bool, len(groupsByKey))
	effGroup := make(map[string]model.ManagedAgentGroup, len(groupsByKey))
	for key, g := range groupsByKey {
		members := membersOfGroup(live, byID, protocols, g, legacyFallback)
		if len(members) == 0 {
			continue
		}
		effGroup[key] = withEffectiveEndpoint(g, members)
		current[providerBlockName(m.Name, g.Suffix)] = true
	}
	claimsElsewhere := otherManagedClaims(db, row.ID, m.ID)
	owned := flatOwnedNames(*m, current, claimsElsewhere)
	// 同步会真正写文件，模型基础字段要尽量完整：只有这里阻塞等 models.dev。
	mdModels, _ := modelsDev.load()
	generated := make([]flatEntry, 0, len(groupsByKey))
	for key, g := range groupsByKey {
		members := membersOfGroup(live, byID, protocols, g, legacyFallback)
		if len(members) == 0 {
			continue
		}
		generated = append(generated, buildFlatGeneratedEntries(rule, effGroup[key], members, m.APIKey, basePrefix, providerBlockName(m.Name, g.Suffix), mdModels)...)
	}
	entries, err := doc.entries()
	if err != nil {
		return "", 0, err
	}
	selfMark := model.ManagedHostMarkID(m.ID)
	knownMarks := knownHostMarkIDs(db)
	ownsEntry := func(e flatEntry) bool {
		if selfMark != "" && slices.Contains(model.ManagedHostMarkIDsIn(e.Cfg), selfMark) {
			return true
		}
		return flatMarkerOwned(flatEntryMarker(e), *m, owned, claimsElsewhere)
	}
	// 孤儿条目：带 host 标记、但标记对应的托管行已经不在了（删行时目标文件
	// 不可达等情况下留下的），别让它当成用户模型留在文件里。
	orphanEntry := func(e flatEntry) bool {
		marks := model.ManagedHostMarkIDsIn(e.Cfg)
		if len(marks) == 0 || claimsElsewhere[flatEntryMarker(e)] {
			return false
		}
		for _, mk := range marks {
			if knownMarks[mk] {
				return false
			}
		}
		return true
	}
	// 生成条目写回本记录原来那条目所在的位置（相对位置不变）：锚点 = 文件里
	// 第一条属于本行的条目；文件里还没有本行的条目时追加到末尾。
	anchor := -1
	for i, e := range entries {
		if ownsEntry(e) {
			anchor = i
			break
		}
	}
	kept := make([]flatEntry, 0, len(entries)+len(generated))
	inserted := false
	for i, e := range entries {
		if i == anchor && !inserted {
			kept = append(kept, generated...)
			inserted = true
		}
		if ownsEntry(e) || orphanEntry(e) {
			continue
		}
		kept = append(kept, e)
	}
	if !inserted {
		kept = append(kept, generated...)
	}
	doc.replace(kept)
	formatted, err := doc.text()
	if err != nil {
		return "", 0, fmt.Errorf("序列化配置失败: %w", err)
	}
	// 凭据库：先写凭据再写文件（与 provider 模式同序）。平铺规则目前没有
	// 声明凭据库的（dsh 是 provider 结构），没有声明时这里 no-op。
	if credSpec := managedCredentialSpec(rule.Name); credSpec != nil {
		if err := syncManagedCredentials(row, key, credSpec, m.APIKey, nil); err != nil {
			return "", 0, err
		}
	}
	if err := writeAgentConfigFileContent(row, formatted, key); err != nil {
		return "", 0, fmt.Errorf("写入失败: %w", err)
	}
	if err := persistFlatManagedContent(db, row, formatted); err != nil {
		return "", 0, err
	}
	recordFlatSyncedBlocks(db, m, current)
	persistEffectiveGroupEndpoints(db, m, groupsByKey, effGroup)
	synced := 0
	for _, e := range generated {
		synced += len(e.Cfg)
	}
	return formatted, synced, nil
}

// removeManagedFlatBlocks deletes every entry this row owns (标记命中
// owned / 根名形态) from the config file, then persists file + cache +
// version. Used when the managed row is deleted; without it the entries
// would silently turn into user models.
func removeManagedFlatBlocks(db *gorm.DB, row *model.AgentConfigFile, m *model.ManagedAgentProvider, key []byte, jpaths model.AgentJsonPaths) error {
	if isYAMLConfigPath(row.Path) {
		return errors.New("平铺模型结构暂不支持 YAML 配置文件")
	}
	content, err := readAgentConfigFileContent(row, key)
	if err != nil {
		return fmt.Errorf("读取失败: %w", err)
	}
	doc, err := parseFlatDoc(content, jpaths.Model)
	if err != nil {
		return err
	}
	entries, err := doc.entries()
	if err != nil {
		return err
	}
	claimsElsewhere := otherManagedClaims(db, row.ID, m.ID)
	owned := flatOwnedNames(*m, nil, claimsElsewhere)
	selfMark := model.ManagedHostMarkID(m.ID)
	kept := make([]flatEntry, 0, len(entries))
	removed := 0
	for _, e := range entries {
		byMark := selfMark != "" && slices.Contains(model.ManagedHostMarkIDsIn(e.Cfg), selfMark)
		if byMark || flatMarkerOwned(flatEntryMarker(e), *m, owned, claimsElsewhere) {
			removed++
			continue
		}
		kept = append(kept, e)
	}
	if removed == 0 {
		return nil
	}
	doc.replace(kept)
	formatted, err := doc.text()
	if err != nil {
		return fmt.Errorf("序列化配置失败: %w", err)
	}
	if err := writeAgentConfigFileContent(row, formatted, key); err != nil {
		return fmt.Errorf("写入失败: %w", err)
	}
	return persistFlatManagedContent(db, row, formatted)
}

// deriveManagedFlatProvider is deriveManagedProvider's flat twin: the
// groups' generated model entries are compared against the file's entries
// carrying the group's marker, and the view carries the lists (wrapped as
// {"models": [...]}) for the diff pane.
func deriveManagedFlatProvider(db *gorm.DB, rule model.AgentTypeRule, row model.AgentConfigFile, liveProviders []model.Provider, content string, m model.ManagedAgentProvider, basePrefix string) managedProviderView {
	view := managedProviderView{ID: m.ID, Name: m.Name, APIKey: m.APIKey, BaseURL: m.BaseURL, SourceName: m.SourceName}
	view.ProviderIDs, _ = m.GetProviderIDs()
	live, deletedIDs := liveProvision(view.ProviderIDs, liveProviders)
	view.StaleProviderIDs = deletedIDs
	storedGroups, _ := m.GetGroups()
	protocols, _ := rule.GetProtocols()
	jpaths, _ := rule.GetJsonPaths()
	byID := make(map[string]model.Provider, len(liveProviders))
	for _, p := range liveProviders {
		byID[p.ID] = p
	}
	stored := mergeGroupsByRuleKey(storedGroups, protocols)
	// 单分组存量行：分组没记自己的 provider_ids 时，成员退回该行的在线供应商。
	var legacyFallback []model.Provider
	if len(stored) == 1 {
		legacyFallback = providersByIDs(view.ProviderIDs, byID)
	}

	for _, group := range stored {
		if len(membersOfGroup(live, byID, protocols, group, legacyFallback)) == 0 {
			view.HiddenGroups = append(view.HiddenGroups, group)
		}
	}

	fileEntries := map[string]map[string]any{}
	if jsonView, err := configJSONView(content, row.Path); err == nil {
		if doc, derr := parseFlatDoc(string(jsonView), jpaths.Model); derr == nil {
			if entries, eerr := doc.entries(); eerr == nil {
				for _, e := range entries {
					fileEntries[flatEntryMarker(e)+"\x00"+e.ID] = e.Cfg
				}
			}
		}
	}

	for _, group := range stored {
		members := membersOfGroup(live, byID, protocols, group, legacyFallback)
		if len(members) == 0 {
			continue
		}
		// 生成用实际端点（存的那个不在成员声明里就跟随声明第一个）。
		eff := withEffectiveEndpoint(group, members)
		mv := managedGroupView{
			Endpoint:     eff.Endpoint,
			Suffix:       group.Suffix,
			ProviderIDs:  group.ProviderIDs,
			ModelSources: group.ModelSources,
		}
		if ruleIndex := matchProtocolIndexByEndpoint(eff.Endpoint, protocols); ruleIndex >= 0 {
			mv.RuleName = protocols[ruleIndex].Name
			mv.RuleTag = matchedEndpointTag(eff.Endpoint, protocols[ruleIndex])
			mv.Hits = endpointsSharingRule(live, eff.Endpoint, protocols)
		}
		if len(mv.Hits) == 0 {
			mv.Hits = []string{eff.Endpoint}
		}
		for _, p := range members {
			mv.ProviderNames = append(mv.ProviderNames, p.Name)
		}
		mv.ModelNames = uniqueSorted(membersModelNamesForEndpoint(members, eff.Endpoint, protocols))
		mv.ModelCount = len(mv.ModelNames)
		blockName := providerBlockName(m.Name, group.Suffix)
		genEntries := buildFlatGeneratedEntries(rule, eff, members, m.APIKey, basePrefix, blockName, modelsDev.peek())
		expected := map[string]any{"models": flatEntriesMap(genEntries)}
		actualEntries := make([]flatEntry, 0, len(genEntries))
		for _, e := range genEntries {
			if cfg, ok := fileEntries[blockName+"\x00"+e.ID]; ok {
				actualEntries = append(actualEntries, flatEntry{ID: e.ID, Cfg: cfg})
			}
		}
		mv.Generated = map[string]any{"models": flatEntriesList(genEntries)}
		if len(actualEntries) > 0 {
			mv.FileProvider = map[string]any{"models": flatEntriesList(actualEntries)}
		}
		var actual map[string]any
		if len(actualEntries) == len(genEntries) {
			actual = map[string]any{"models": flatEntriesMap(actualEntries)}
		}
		mv.Pending = !deepEqualJSON(expected, actual)
		if mv.Pending {
			view.PendingSync = true
		}
		mv.PendingFields = countDiffLeaves(expected, actual)
		view.PendingFields += mv.PendingFields
		view.Groups = append(view.Groups, mv)
	}
	return view
}

// flatEntriesMap collapses entries into the {id: cfg} comparison form.
func flatEntriesMap(entries []flatEntry) map[string]any {
	out := make(map[string]any, len(entries))
	for _, e := range entries {
		out[e.ID] = e.Cfg
	}
	return out
}

// flatEntriesList renders entries as the display list (the file's shape).
func flatEntriesList(entries []flatEntry) []any {
	out := make([]any, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Cfg)
	}
	return out
}

package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func fakeModelsDevServer(status int, providerName string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"%s":{"name":"%s","models":{"m1":{"name":"M1","cost":{"input":1,"output":2},"limit":{"context":1000,"output":100},"modalities":{"input":["text"],"output":["text"]}}}}}`,
			providerName, providerName)
	}))
}

func TestFindModelsDevRow_normalizesHyphensAndSpaces(t *testing.T) {
	models := []modelsDevModel{
		{ID: "glm-5.3", Name: "GLM-5.3", ProviderName: "Zhipu AI"},
		{ID: "zai/glm-5.3", Name: "GLM-5.3", ProviderName: "Z.AI"},
		{ID: "kimi-k3", Name: "Kimi K3", ProviderName: "Moonshot AI"},
	}
	cases := []struct {
		name     string
		model    string
		supplier string
		wantID   string
	}{
		{name: "exact", model: "glm-5.3", supplier: "Zhipu AI", wantID: "glm-5.3"},
		{name: "hyphen stripped", model: "GLM5.3", supplier: "Zhipu AI", wantID: "glm-5.3"},
		{name: "hyphen stripped qualified", model: "GLM5.3", supplier: "Z.AI", wantID: "zai/glm-5.3"},
		{name: "space stripped", model: "KimiK3", supplier: "Moonshot AI", wantID: "kimi-k3"},
		{name: "space variant", model: "Kimi K3", supplier: "Moonshot AI", wantID: "kimi-k3"},
	}
	for _, tc := range cases {
		row, ok := findModelsDevRow(models, tc.model, tc.supplier)
		if !ok {
			t.Fatalf("%s: expected match for %q/%q", tc.name, tc.model, tc.supplier)
		}
		if row.ID != tc.wantID {
			t.Fatalf("%s: got %q, want %q", tc.name, row.ID, tc.wantID)
		}
	}
}

func TestFindModelsDevRow_mismatch(t *testing.T) {
	models := []modelsDevModel{
		{ID: "glm-5.3", Name: "GLM-5.3", ProviderName: "Zhipu AI"},
	}
	if _, ok := findModelsDevRow(models, "gpt-4o", "Zhipu AI"); ok {
		t.Fatal("expected no match for unrelated model")
	}
	if _, ok := findModelsDevRow(models, "glm-5.3", "OpenAI"); ok {
		t.Fatal("expected no match for unrelated supplier")
	}
}

func TestModelsDevURLs(t *testing.T) {
	t.Setenv("HAPIY_MODELS_DEV_URL", "")
	urls := modelsDevURLs()
	if len(urls) < 2 || urls[0] != modelsDevURL {
		t.Fatalf("default urls = %v, want official first then mirrors", urls)
	}

	t.Setenv("HAPIY_MODELS_DEV_URL", " https://a.example/api.json , , https://b.example/api.json ")
	custom := modelsDevURLs()
	if len(custom) != 2 || custom[0] != "https://a.example/api.json" || custom[1] != "https://b.example/api.json" {
		t.Fatalf("override urls = %v", custom)
	}
}

func TestFetchModelsDevPrefersOfficial(t *testing.T) {
	official := fakeModelsDevServer(http.StatusOK, "official")
	defer official.Close()
	mirror := fakeModelsDevServer(http.StatusOK, "mirror")
	defer mirror.Close()
	t.Setenv("HAPIY_MODELS_DEV_URL", official.URL+","+mirror.URL)

	models, err := fetchModelsDev()
	if err != nil {
		t.Fatalf("fetch failed: %v", err)
	}
	if len(models) != 1 || models[0].ProviderName != "official" {
		t.Fatalf("got %+v, want official source", models)
	}
}

func TestFetchModelsDevFallsBackToMirror(t *testing.T) {
	official := fakeModelsDevServer(http.StatusBadGateway, "official")
	defer official.Close()
	mirror := fakeModelsDevServer(http.StatusOK, "mirror")
	defer mirror.Close()
	t.Setenv("HAPIY_MODELS_DEV_URL", official.URL+","+mirror.URL)

	models, err := fetchModelsDev()
	if err != nil {
		t.Fatalf("fetch failed: %v", err)
	}
	if len(models) != 1 || models[0].ProviderName != "mirror" {
		t.Fatalf("got %+v, want mirror source", models)
	}
}

func TestFetchModelsDevAllFail(t *testing.T) {
	official := fakeModelsDevServer(http.StatusBadGateway, "official")
	defer official.Close()
	mirror := fakeModelsDevServer(http.StatusBadGateway, "mirror")
	defer mirror.Close()
	t.Setenv("HAPIY_MODELS_DEV_URL", official.URL+","+mirror.URL)

	if _, err := fetchModelsDev(); err == nil {
		t.Fatal("expected error when all sources fail")
	}
}

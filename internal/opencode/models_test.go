package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

const modelFixture = `{"data":[
 {"id":"one","providerID":"opencode","name":"One Free","enabled":true,"status":"active","capabilities":{"tools":true},"cost":[{"input":0,"output":0}],"settings":{"apiKey":"never-display-this"}},
 {"id":"two","providerID":"opencode","name":"Two Free","enabled":true,"status":"active","capabilities":{"tools":true},"cost":[{"input":0,"output":0}]},
 {"id":"paid","providerID":"opencode","enabled":true,"status":"active","capabilities":{"tools":true},"cost":[{"input":0,"output":1}]},
 {"id":"unknown-price","providerID":"opencode","enabled":true,"status":"active","capabilities":{"tools":true},"cost":[{}]},
 {"id":"disabled","providerID":"opencode","enabled":false,"status":"active","capabilities":{"tools":true},"cost":[{"input":0,"output":0}]},
 {"id":"tiered-paid","providerID":"opencode","enabled":true,"status":"active","capabilities":{"tools":true},"cost":[{"input":0,"output":0},{"input":1,"output":1}]},
 {"id":"no-tools","providerID":"opencode","enabled":true,"status":"active","cost":[{"input":0,"output":0}]}
]}`

func TestGlobalModelAcrossExistingSessions(t *testing.T) {
	var events []string
	failSwitch := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/model":
			if r.URL.Query().Get("location[directory]") != "/workspace" {
				t.Error("missing location-scoped catalog")
			}
			w.Write([]byte(modelFixture))
		case strings.HasSuffix(r.URL.Path, "/model"):
			var body struct {
				Model struct{ ID, ProviderID string }
			}
			json.NewDecoder(r.Body).Decode(&body)
			events = append(events, r.URL.Path+":"+body.Model.ProviderID+"/"+body.Model.ID)
			if failSwitch {
				w.WriteHeader(400)
			} else {
				w.WriteHeader(204)
			}
		case strings.HasSuffix(r.URL.Path, "/prompt"):
			events = append(events, "prompt")
			w.Write([]byte(`{}`))
		case strings.HasSuffix(r.URL.Path, "/wait"):
			w.WriteHeader(204)
		case strings.HasSuffix(r.URL.Path, "/message"):
			w.Write([]byte(`{"data":[{"type":"idle","outcome":"succeeded"},{"type":"assistant","finish":"stop","content":[{"type":"text","text":"done"}]},{"id":"msg_discord_request","type":"user"}]}`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "", "/workspace")
	ctx := context.Background()
	if _, err := c.SelectModel(ctx, "opencode/two"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"existing-thread", "existing-other"} {
		if _, err := c.Ask(ctx, id, "request", "hello"); err != nil {
			t.Fatal(err)
		}
	}
	want := "/api/session/existing-thread/model:opencode/two,prompt,/api/session/existing-other/model:opencode/two,prompt"
	if strings.Join(events, ",") != want {
		t.Fatalf("global model was not applied before prompts: %v", events)
	}
	if _, err := c.SelectModel(ctx, "opencode/no-tools"); !errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("model without tools accepted: %v", err)
	}
	if c.selectedModel.String() != "opencode/two" {
		t.Fatalf("failed selection changed current model: %s", c.selectedModel)
	}
	failSwitch = true
	if _, err := c.Ask(ctx, "existing-thread", "request", "hello"); err == nil {
		t.Fatal("model switch failure silently fell back")
	}
	if events[len(events)-1] == "prompt" {
		t.Fatal("prompt admitted after failed switch")
	}
}

func TestLiveModelSelection(t *testing.T) {
	if os.Getenv("DICOCO_OPENCODE_MODEL_TEST") != "1" {
		t.Skip("set DICOCO_OPENCODE_MODEL_TEST=1; no inference calls")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c, stop, err := Start(ctx, "opencode", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	models, err := c.catalog(ctx)
	for i := 0; err == nil && len(models) == 0 && i < 20; i++ {
		time.Sleep(500 * time.Millisecond)
		models, err = c.catalog(ctx)
	}
	if err != nil || len(models) == 0 {
		t.Fatalf("actual model catalog: %d models, %v", len(models), err)
	}
	selected, err := c.SelectModel(ctx, models[0].String())
	if err != nil {
		t.Fatal(err)
	}
	id, err := c.Create(ctx, "Global model API compatibility check")
	if err != nil {
		t.Fatal(err)
	}
	defer c.request(ctx, "DELETE", "/api/session/"+id, nil, nil)
	if err := c.request(ctx, "POST", "/api/session/"+id+"/model", map[string]any{"model": map[string]string{"id": selected.ID, "providerID": selected.ProviderID}}, nil); err != nil {
		t.Fatal(err)
	}
	var response struct{ Data struct{ Model Model } }
	if err := c.request(ctx, "GET", "/api/session/"+id, nil, &response); err != nil {
		t.Fatal(err)
	}
	if response.Data.Model.ID != selected.ID || response.Data.Model.ProviderID != selected.ProviderID {
		t.Fatalf("model selection was not applied: %+v", response.Data.Model)
	}
	t.Logf("actual API: %d models; session model selection verified without inference", len(models))
}

func TestSelectPaidModelWaitsForCatalogAndSkipsRouters(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		if calls == 1 {
			// OpenCode answers with an empty catalog right after startup.
			w.Write([]byte(`{"data":[]}`))
			return
		}
		w.Write([]byte(`{"data":[
 {"id":"anthropic/claude-haiku-5.5","providerID":"openrouter","name":"Haiku","enabled":true,"status":"active","capabilities":{"tools":true},"cost":[{"input":0.1,"output":0.5}]},
 {"id":"anthropic/claude-opus-5.5","providerID":"openrouter","name":"Opus","enabled":true,"status":"active","capabilities":{"tools":true},"cost":[{"input":4,"output":20}]},
 {"id":"openrouter/auto","providerID":"openrouter","name":"Auto","enabled":true,"status":"active","capabilities":{"tools":true},"cost":[{"input":0,"output":0}]},
 {"id":"openrouter/free","providerID":"openrouter","name":"Free Router","enabled":true,"status":"active","capabilities":{"tools":true},"cost":[{"input":0,"output":0}]},
 {"id":"gemma:free","providerID":"openrouter","name":"Gemma","enabled":true,"status":"active","capabilities":{"tools":true},"cost":[{"input":0,"output":0}]}
]}`))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, "", "/workspace")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m, err := c.SelectModel(ctx, "openrouter/anthropic/claude-haiku-5.5")
	if err != nil || m.String() != "openrouter/anthropic/claude-haiku-5.5" || calls < 2 {
		t.Fatalf("paid configured model: %v %v after %d calls", m, err, calls)
	}
	if _, err := c.SelectModel(ctx, "openrouter/openrouter/auto"); !errors.Is(err, ErrModelUnavailable) {
		t.Fatalf("router accepted: %v", err)
	}
	if _, err := c.SelectModel(ctx, "openrouter/openrouter/free"); err != nil {
		t.Fatalf("free router rejected: %v", err)
	}
}

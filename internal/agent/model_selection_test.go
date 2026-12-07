package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	agentv1 "cursor-byok/internal/protocodec/gen/agent/v1"
	inferencev1 "cursor-byok/internal/protocodec/gen/inference/v1"
	"google.golang.org/protobuf/proto"
)

func TestAgentSessionModelSelection(t *testing.T) {
	adapters := []AdapterTarget{{Model: "default"}, {Model: "alternate", StableID: "picker-id"}}
	for _, tt := range []struct{ name, requested, legacy, display, want string }{
		{"requested only", "picker-id", "", "", "alternate"},
		{"explicit switch", "alternate", "default", "", "alternate"},
		{"resolved auto", "auto", "picker-id", "", "alternate"},
		{"legacy display", "", "old-name", "picker-id", "alternate"},
		{"no selection", "", "", "", "default"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			run := &agentv1.AgentRunRequest{}
			if tt.requested != "" {
				run.RequestedModel = &agentv1.RequestedModel{ModelId: tt.requested}
			}
			if tt.legacy != "" || tt.display != "" {
				run.ModelDetails = &agentv1.ModelDetails{ModelId: tt.legacy, DisplayModelId: tt.display}
			}
			var sess Session
			extractIntoSession(&sess, &agentv1.AgentClientMessage{Message: &agentv1.AgentClientMessage_RunRequest{RunRequest: run}})
			got, ok := ResolveAdapterForAgentSession(adapters, &sess)
			if !ok || got.Model != tt.want {
				t.Fatalf("selected %q, want %q", got.Model, tt.want)
			}
		})
	}
}

func TestInferenceModelSelectionAtProvider(t *testing.T) {
	for _, tt := range []struct{ name, requested, model, run, want string }{
		{"explicit switch", "picker-b", "model-a", "model-a", "model-b"},
		{"resolved identifier", "auto", "picker-b", "model-a", "model-b"},
		{"inherited run selection", "auto", "", "picker-b", "model-b"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			type call struct{ path, model string }
			got := make(chan call, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req openAIRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
				}
				select {
				case got <- call{r.URL.Path, req.Model}:
				default:
					t.Error("unexpected second provider request")
				}
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"OK\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			}))
			defer server.Close()
			adapters := []AdapterTarget{
				{Model: "model-a", StableID: "picker-a", BaseURL: server.URL + "/provider-a", APIKey: "fixture"},
				{Model: "model-b", StableID: "picker-b", BaseURL: server.URL + "/provider-b", APIKey: "fixture"},
			}
			req := &inferencev1.InferenceStreamRequest{}
			if err := proto.Unmarshal(providerTestRequest(), req); err != nil {
				t.Fatal(err)
			}
			req.RequestedModel = &inferencev1.InferenceRequestedModel{ModelId: tt.requested}
			if tt.model != "" {
				req.ModelId = proto.String(tt.model)
			}
			ctx := context.Background()
			var output bytes.Buffer
			run := &inferencev1.InferenceRequestedModel{ModelId: tt.run}
			target, _ := ResolveAdapterForModel(adapters, tt.run)
			err := runLocalInferenceInvocation(ctx, &inferencev1.RunInferenceInvokeModel{Request: req}, target, run, func() []AdapterTarget { return adapters }, &inferenceRunWriter{ctx: ctx, writer: &output})
			if err != nil {
				t.Fatal(err)
			}
			select {
			case c := <-got:
				if c.path != "/provider-b/chat/completions" || c.model != tt.want {
					t.Errorf("request sent to %s with model %q, want provider-b with %q", c.path, c.model, tt.want)
				}
			default:
				t.Error("missing provider request")
			}
		})
	}
}

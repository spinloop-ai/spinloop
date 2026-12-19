// Command stubgateway is the fake gateway of the durable-workload example:
// enough of the OpenAI surface for a factory run to start (health), admit
// items whose models the run resolves locally, and let a stub agent's
// inference arrive (chat completions). It knows nothing of fleets or nodes;
// this example tests where the work stands, not where the tokens route.
package main

import (
	"encoding/json"
	"flag"
	"log"
	"net/http"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:4111", "the address to serve")
	flag.Parse()

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"ok":true}`)
	})
	mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
		write(w, `{"object":"list","data":[{"id":"durable-model","object":"model"}]}`)
	})
	mux.HandleFunc("/v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     "stub-completion",
			"object": "chat.completion",
			"model":  body.Model,
			"choices": []map[string]any{{
				"index": 0,
				"message": map[string]string{
					"role": "assistant", "content": "Hello from the stub gateway",
				},
				"finish_reason": "stop",
			}},
		})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "the stub gateway serves /health, /v1/models and /v1/chat/completions", http.StatusNotFound)
	})

	log.Printf("stub gateway on %s", *addr)
	log.Fatal(http.ListenAndServe(*addr, mux))
}

func write(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

// Command fakeslack runs the fake Slack of internal/chatops/slacktest for the checks in
// scripts/verify: the Web API (chat.postMessage, chat.update also of a reply in a thread,
// chat.postEphemeral, views.open, auth.test, auth.revoke and conversations.list, .info and
// .join on a workspace of five channels), the response_url and the Socket Mode WebSocket,
// with a control API for the check. Never use it for a real control plane.
//
// Usage: fakeslack --addr 127.0.0.1:7191 --bot-token xoxb-... --app-token xapp-...
//
// The control API:
//
//	GET  /control/calls     each call to the Web API and to the response_url, in order
//	GET  /control/acks      each ack of an envelope with its payload, in order
//	GET  /control/sockets   the number of open sockets
//	POST /control/envelope  sends {"type": ..., "payload": ..., "envelope_id": ...} on the
//	                        newest socket. An empty envelope_id gets a new one. It answers
//	                        {"envelope_id": ...}. The trigger_id of the payload can open
//	                        one view with views.open in the next 3 seconds
//	POST /control/event     sends an events_api envelope with {"type": ...}, such as
//	                        tokens_revoked or app_uninstalled, on the newest socket. For
//	                        app_mention it takes "user", "channel", "thread_ts" and
//	                        "text", the text after the mention of the app, and answers the
//	                        "ts" of the message too
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/statik/site-reliability-clanker/internal/chatops/slacktest"
)

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		fmt.Fprintln(os.Stderr, "fakeslack: write an answer:", err)
	}
}

// envelope sends an envelope on the newest socket.
func envelope(fake *slacktest.Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Type       string          `json:"type"`
			Payload    json.RawMessage `json:"payload"`
			EnvelopeID string          `json:"envelope_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Type == "" {
			http.Error(w, "the body must be JSON with a type and a payload", http.StatusBadRequest)
			return
		}
		socket := fake.Newest()
		if socket == nil {
			http.Error(w, "the app has no open socket", http.StatusConflict)
			return
		}
		id := body.EnvelopeID
		var err error
		if id == "" {
			id, err = socket.Send(body.Type, body.Payload)
		} else {
			err = socket.SendID(id, body.Type, body.Payload)
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		writeJSON(w, map[string]string{"envelope_id": id})
	}
}

// event sends an events_api envelope of the app on the newest socket.
func event(fake *slacktest.Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Type     string `json:"type"`
			User     string `json:"user"`
			Channel  string `json:"channel"`
			ThreadTS string `json:"thread_ts"`
			Text     string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Type == "" {
			http.Error(w, "the body must be JSON with the type of the event", http.StatusBadRequest)
			return
		}
		payload, ts := slacktest.Event(body.Type), ""
		if body.Type == "app_mention" {
			payload, ts = fake.Mention(body.User, body.Channel, body.ThreadTS, body.Text)
		}
		id, err := fake.Send("events_api", payload)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		writeJSON(w, map[string]string{"envelope_id": id, "ts": ts})
	}
}

func run() error {
	addr := flag.String("addr", "127.0.0.1:7191", "listen address")
	bot := flag.String("bot-token", "", "the bot token (xoxb-) that the fake accepts")
	app := flag.String("app-token", "", "the app-level token (xapp-) that the fake accepts")
	flag.Parse()
	if *bot == "" || *app == "" {
		return errors.New("set --bot-token and --app-token")
	}
	fake := slacktest.New(*bot, *app)
	mux := http.NewServeMux()
	mux.Handle("/", fake.Handler())
	mux.HandleFunc("GET /control/calls", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, fake.Calls(""))
	})
	mux.HandleFunc("GET /control/acks", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, fake.Acks())
	})
	mux.HandleFunc("GET /control/sockets", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]int{"open": len(fake.Sockets()), "opened": fake.Opened()})
	})
	mux.HandleFunc("POST /control/envelope", envelope(fake))
	mux.HandleFunc("POST /control/event", event(fake))
	server := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	return server.ListenAndServe()
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fakeslack:", err)
		os.Exit(1)
	}
}

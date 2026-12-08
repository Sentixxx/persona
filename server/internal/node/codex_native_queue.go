package node

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Read the native persistent queue once per home per inventory pass, including desktop
// owners without a shared RPC endpoint. No queue editing capability is implied.
func codexNativeQueue(home string) (map[string][]string, error) {
	paths, _ := filepath.Glob(filepath.Join(home, "queue_*.sqlite"))
	db, version := "", -1
	for _, path := range paths {
		v, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "queue_"), ".sqlite"))
		if err == nil && v > version {
			db, version = path, v
		}
	}
	out := map[string][]string{}
	if db == "" {
		return out, nil
	}
	var rows []struct {
		Thread  string `json:"thread_id"`
		Payload string `json:"payload_json"`
	}
	if err := querySQLite(context.Background(), db, "SELECT thread_id, payload_json FROM queued_items ORDER BY thread_id, queue_order, created_at_ms, id", &rows); err != nil {
		return nil, err
	}
	for _, row := range rows {
		var payload struct {
			UserInput *struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
					Path string `json:"path"`
				} `json:"content"`
			} `json:"UserInput"`
		}
		if json.Unmarshal([]byte(row.Payload), &payload) != nil || payload.UserInput == nil {
			continue
		}
		var parts []string
		for _, input := range payload.UserInput.Content {
			switch input.Type {
			case "text":
				parts = append(parts, input.Text)
			case "localImage":
				parts = append(parts, "<attached_images>\n"+input.Path+"\n</attached_images>")
			}
		}
		out[row.Thread] = append(out[row.Thread], strings.Join(parts, "\n\n"))
	}
	return out, nil
}

// codexNativeQueueWithin keeps queue discovery inside Core's bounded per-home read pool.
func (n *Node) codexNativeQueueWithin(home string, deadline time.Time) map[string][]string {
	var queues map[string][]string
	var readErr error
	_, ready := n.codices.index.probe(home, deadline, func() []string {
		queues, readErr = codexNativeQueue(home)
		return nil
	})
	if !ready || readErr != nil {
		return nil
	}
	return queues
}

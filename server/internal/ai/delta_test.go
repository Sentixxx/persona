package ai

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

type deltaReader func([]byte) (int, error)

func (read deltaReader) Read(buffer []byte) (int, error) { return read(buffer) }

func deltaClient(api string, respond func() (int, io.Reader)) *Client {
	return NewWith(Config{API: api, BaseURL: "https://example.com", APIKey: "example", Model: "model"},
		roundTripFunc(func(*http.Request) (*http.Response, error) {
			status, body := respond()
			return &http.Response{StatusCode: status, Body: io.NopCloser(body)}, nil
		}))
}

func TestOnDeltaStreamsVisibleText(t *testing.T) {
	for _, test := range []struct {
		api, first, rest string
		truncated        bool
	}{
		{"messages", `data: {"type":"content_block_start","content_block":{"type":"thinking","text":"hidden"}}
data: {"type":"content_block_start","content_block":{"type":"text","text":" hi"}}
`, `data: {"type":"content_block_delta","delta":{"type":"text_delta","text":""}}
data: {"type":"content_block_delta","delta":{"type":"input_json_delta","text":"hidden"}}
data: {"type":"content_block_delta","delta":{"type":"thinking_delta","text":"hidden"}}
data: {"type":"content_block_delta","delta":{"type":"text_delta","text":" 🌻\n"}}
data: {"type":"message_delta","delta":{"stop_reason":"max_tokens"}}
data: {"type":"message_stop"}`, true},
		{"responses", `data: {"type":"response.output_text.delta","delta":" hi"}
`, `data: {"type":"response.reasoning_text.delta","delta":"hidden"}
data: {"type":"response.reasoning_summary_text.delta","delta":"hidden"}
data: {"type":"response.function_call_arguments.delta","delta":"hidden"}
data: {"type":"response.output_text.delta","delta":""}
data: {"type":"response.output_text.delta","delta":" 🌻\n"}
data: {"type":"response.completed"}`, false},
		{"chat", `data: {"choices":[{"index":1,"delta":{"content":"hidden"}},{"delta":{"content":" hi","reasoning":"hidden"}}]}
`, `data: {"choices":[{"delta":{"tool_calls":[{}],"reasoning_content":"hidden","content":""}}]}
data: {"choices":[{"delta":{"content":" 🌻\n"},"finish_reason":"length"}]}
data: [DONE]`, true},
	} {
		for _, cut := range []bool{false, true} {
			t.Run(test.api+map[bool]string{true: "/cut", false: "/complete"}[cut], func(t *testing.T) {
				var parts []string
				calls, resolutions := 0, 0
				client := deltaClient(test.api, func() (int, io.Reader) {
					calls++
					rest := strings.NewReader(test.rest)
					return 200, io.MultiReader(strings.NewReader(test.first+"\n"), deltaReader(func(buffer []byte) (int, error) {
						if !slices.Equal(parts, []string{" hi"}) {
							t.Fatalf("before next read got %q", parts)
						}
						if cut {
							return 0, io.ErrUnexpectedEOF
						}
						count, err := rest.Read(buffer)
						if rest.Len() == 0 {
							err = io.EOF
						}
						return count, err
					}))
				})
				resolved := NewResolved(func(context.Context) (*Client, error) {
					resolutions++
					return client, nil
				})
				reply, err := resolved.Chat(t.Context(), Request{MaxTokens: 32, DisableThinking: true,
					OnDelta: func(delta string) { parts = append(parts, delta) }})
				if calls != 1 || resolutions != 1 {
					t.Fatalf("requests = %d, resolutions = %d", calls, resolutions)
				}
				if cut {
					if !errors.Is(err, io.ErrUnexpectedEOF) || !slices.Equal(parts, []string{" hi"}) {
						t.Fatalf("cut stream = %q, %v", parts, err)
					}
					return
				}
				if err != nil || reply.Truncated != test.truncated || !slices.Equal(parts, []string{" hi", " 🌻\n"}) || reply.Text != strings.Join(parts, "") {
					t.Fatalf("reply = %+v, deltas = %q, error = %v", reply, parts, err)
				}
			})
		}
	}
}

func TestOnDeltaWholeJSON(t *testing.T) {
	for _, test := range []struct {
		api, body, want string
		refusal         bool
	}{
		{"messages", `{"content":[{"type":"text","text":" hi"},{"type":"thinking","text":"hidden"},{"type":"tool_use","text":"hidden"},{"type":"text","text":"! "}]}`, " hi! ", false},
		{"responses", `{"output":[{"type":"reasoning","content":[{"type":"output_text","text":"hidden"}]},{"type":"message","content":[{"type":"output_text","text":" hi"},{"type":"reasoning_text","text":"hidden"},{"type":"output_text","text":"! "}]}]}`, " hi! ", false},
		{"responses", `{"status":"completed","output_text":" hi! "}`, " hi! ", false},
		{"chat", `{"choices":[{"index":1,"message":{"content":"hidden"}},{"message":{"reasoning":"hidden","content":" hi! "},"finish_reason":"stop"}]}`, " hi! ", false},
		{"messages", `{"content":[]}`, "", false},
		{"responses", `{"output":[]}`, "", false},
		{"chat", `{"choices":[{"message":{"content":""},"finish_reason":"length"}]}`, "", false},
		{"messages", `{"content":[{"type":"text","text":"hidden"}],"stop_reason":"refusal"}`, "", true},
		{"responses", `{"output":[{"type":"message","content":[{"type":"refusal","text":"hidden"}]}]}`, "", true},
		{"chat", `{"choices":[{"message":{"content":"hidden","refusal":"no"}}]}`, "", true},
	} {
		t.Run(test.api, func(t *testing.T) {
			client := deltaClient(test.api, func() (int, io.Reader) { return 200, strings.NewReader(" \n" + test.body) })
			var parts []string
			reply, err := client.Chat(t.Context(), Request{OnDelta: func(part string) { parts = append(parts, part) }})
			if (err != nil) != test.refusal || errors.Is(err, ErrRefused) != test.refusal || reply.Text != test.want ||
				strings.Join(parts, "") != reply.Text || len(parts) > 1 || slices.Contains(parts, "") {
				t.Fatalf("reply = %+v, deltas = %q, error = %v", reply, parts, err)
			}
			if test.api != "messages" {
				if _, err := client.Chat(t.Context(), Request{}); !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatalf("legacy non-SSE error = %v", err)
				}
			}
		})
	}
}

func TestOnDeltaTerminalErrorsNeverReplay(t *testing.T) {
	for _, test := range []struct {
		api, start, failure string
	}{
		{"messages", `{"type":"content_block_delta","delta":{"type":"text_delta","text":"partial"}}`,
			`{"type":"error","error":{"type":"api_error","message":"try again"}}`},
		{"responses", `{"type":"response.output_text.delta","delta":"partial"}`,
			`{"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"}}}`},
		{"chat", `{"choices":[{"delta":{"content":"partial"}}]}`,
			`{"error":{"message":"Unsupported parameter: 'reasoning_effort'"}}`},
	} {
		t.Run(test.api, func(t *testing.T) {
			calls := 0
			client := deltaClient(test.api, func() (int, io.Reader) {
				calls++
				return 200, strings.NewReader("data: " + test.start + "\n\ndata: " + test.failure + "\n\n")
			})
			var parts []string
			_, err := client.Chat(t.Context(), Request{MaxTokens: 24, DisableThinking: true,
				OnDelta: func(text string) { parts = append(parts, text) }})
			if err == nil || calls != 1 || !slices.Equal(parts, []string{"partial"}) {
				t.Fatalf("requests = %d, deltas = %q, error = %v", calls, parts, err)
			}
		})
	}
}

func TestOnDeltaCompatibilityRetriesOnlyBeforeStream(t *testing.T) {
	for _, fail := range []bool{false, true} {
		requests := 0
		var parts []string
		transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if len(parts) != 0 {
				t.Fatalf("replayed after %q", parts)
			}
			var body map[string]json.RawMessage
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			requests++
			status := http.StatusBadRequest
			var raw string
			switch {
			case body["reasoning_effort"] != nil:
				raw = `{"error":{"message":"Unsupported parameter: 'reasoning_effort'"}}`
			case body["max_tokens"] != nil:
				raw = `{"error":{"message":"max_tokens is unsupported; use max_completion_tokens"}}`
			case body["stream_options"] != nil:
				raw = `{"error":{"message":"Unrecognized request argument supplied: stream_options"}}`
			default:
				status = 200
				raw = "data: " + `{"choices":[{"delta":{"content":"ok"}}]}` + "\n\n"
				if fail {
					raw += `data: {"error":{"message":"Unsupported parameter: 'reasoning_effort'"}}`
				} else {
					raw += "data: [DONE]"
				}
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(raw))}, nil
		})
		client := NewWith(Config{API: "chat", APIKey: "example", BaseURL: "https://example.com", Model: rand.Text()}, transport)
		reply, err := client.Chat(t.Context(), Request{DisableThinking: true, MaxTokens: 12, OnDelta: func(part string) { parts = append(parts, part) }})
		if requests != 4 || (err != nil) != fail || !slices.Equal(parts, []string{"ok"}) || (!fail && reply.Text != "ok") {
			t.Fatalf("requests = %d, deltas = %q, reply = %+v, error = %v", requests, parts, reply, err)
		}
	}
}

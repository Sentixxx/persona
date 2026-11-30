package hub

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
)

// connectPhoneWithOS connects device's app, sends client_hello with osName ("iOS", "iPadOS", "Android", …), and
// registers its phone tools.
func connectPhoneWithOS(t *testing.T, h *Hub, device, name, platform, osName string, tools ...string) *client {
	t.Helper()
	c := &client{hub: h, device: "dev_" + device, role: roleFull, out: make(chan []byte, 16)}
	addTestClient(h, c)
	if osName != "" {
		helloPlatform := platform
		if platform == "ios" {
			helloPlatform = "ios-app"
		}
		hello, _ := json.Marshal(map[string]any{
			"type":     "client_hello",
			"platform": helloPlatform,
			"version":  "1.4.0+52",
			"os":       map[string]any{"name": osName, "version": "26.0"},
		})
		h.onClientHello(c, hello)
		// Drain the hello ack so answerPhoneCall only sees tool_call frames.
		select {
		case <-c.out:
		default:
		}
	}
	reg, _ := json.Marshal(map[string]any{
		"type":        "register_phone",
		"device_id":   device,
		"device_name": name,
		"platform":    platform,
		"tools":       phoneToolsNamed(tools...),
	})
	h.onClientMessage(context.Background(), c, reg)
	waitHelloWrites(t, h)
	return c
}

func seedDeviceOS(h *Hub, credential, osName string) {
	h.mu.Lock()
	if h.clientOS == nil {
		h.clientOS = map[string]string{}
	}
	h.clientOS[credential] = osName
	h.mu.Unlock()
}

func TestHealthToolRoutesToIOSAndSkipsMoreRecentIPadOS(t *testing.T) {
	for _, tool := range []string{"phone_health_summary", "phone_workouts_recent", "phone_workout_detail"} {
		t.Run(tool, func(t *testing.T) {
			h, _, _ := primaryPhoneHub(t, tool, "phone_device_info")
			iphone := connectPhoneWithOS(t, h, "iphone", "Test iPhone", "ios", "iOS", tool, "phone_device_info")
			// Even an older iPad build that erroneously announces health tools and was active more recently is skipped.
			ipad := connectPhoneWithOS(t, h, "ipad", "Test iPad", "ios", "iPadOS", tool, "phone_device_info")
			h.onClientMessage(context.Background(), ipad, []byte(`{"type":"ping"}`))

			if got := h.phoneClient(tool); got != iphone {
				t.Fatalf("phoneClient(%s) = %v, want iPhone", tool, got)
			}
			done := callPhoneAsync(h, tool, `{}`)
			answerPhoneCall(t, h, iphone, tool, `{"ok":true}`)
			if got := <-done; got.IsError || textOf(got) != `{"ok":true}` {
				t.Fatalf("result = %+v, want iPhone answer", got)
			}
			noCallTo(t, ipad)
		})
	}
}

func TestHealthToolWakesOfflineIOSAndNeverCallsConnectedIPadOS(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _, sink := primaryPhoneHub(t, "phone_health_summary", "phone_workouts_recent", "phone_device_info")
		seedDeviceOS(h, "dev_iphone", "iOS")
		// Charging iPad stays online (even claiming health tools from an older build).
		ipad := connectPhoneWithOS(t, h, "ipad", "Test iPad", "ios", "iPadOS", "phone_health_summary", "phone_device_info")

		done := callPhoneAsync(h, "phone_health_summary", `{}`)
		synctest.Wait()
		if got := sink.count("iphone", "background", ""); got != 1 {
			t.Fatalf("pushes to iPhone = %d, want 1 wake", got)
		}
		if got := sink.count("ipad", "background", ""); got != 0 {
			t.Fatalf("pushes to iPad = %d, want 0", got)
		}
		noCallTo(t, ipad)

		iphone := connectPhoneWithOS(t, h, "iphone", "Test iPhone", "ios", "iOS", "phone_health_summary", "phone_device_info")
		answerPhoneCall(t, h, iphone, "phone_health_summary", `{"days":[]}`)
		if got := <-done; got.IsError || textOf(got) != `{"days":[]}` {
			t.Fatalf("result = %+v, want woken iPhone answer", got)
		}
		noCallTo(t, ipad)
	})
}

func TestHealthToolReportsIOSWakeFailureInsteadOfIPadNotOffered(t *testing.T) {
	for _, tc := range []struct {
		name      string
		ipadTools []string
	}{
		{"iPad online without health tools", []string{"phone_device_info"}},
		{"older iPad online falsely offering health tools", []string{"phone_device_info", "phone_health_summary"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, _, sink := primaryPhoneHub(t, "phone_health_summary", "phone_device_info")
				seedDeviceOS(h, "dev_iphone", "iOS")
				ipad := connectPhoneWithOS(t, h, "ipad", "Test iPad", "ios", "iPadOS", tc.ipadTools...)

				start := time.Now()
				got := h.callPhone(t.Context(), "phone_health_summary", nil)
				if waited := time.Since(start); waited < 20*time.Second {
					t.Fatalf("waited %v, want full 20s iPhone wake attempt", waited)
				}
				text := textOf(got)
				if !got.IsError || text != phoneNotConnected {
					t.Fatalf("result = %+v, want %q (must not be masked by connected iPad)", got, phoneNotConnected)
				}
				if strings.Contains(text, "Test iPad") || strings.Contains(text, "turned off or not allowed") {
					t.Fatalf("iPhone wake failure was masked by iPad not-offered message: %q", text)
				}
				synctest.Wait()
				if got := sink.count("iphone", "background", ""); got != 1 {
					t.Fatalf("pushes to iPhone = %d, want 1 wake", got)
				}
				if got := sink.count("ipad", "background", ""); got != 0 {
					t.Fatalf("pushes to iPad = %d, want 0", got)
				}
				noCallTo(t, ipad)
			})
		})
	}
}

func TestHealthToolReportsIOSOfflineWhenPushUnavailableBesideOnlineIPad(t *testing.T) {
	h, _, _ := primaryPhoneHub(t, "phone_device_info")
	h.push.relay = nil // push not ready
	h.push.devices = map[string]Device{}
	seedDeviceOS(h, "dev_iphone", "iOS")
	ipad := connectPhoneWithOS(t, h, "ipad", "Test iPad", "ios", "iPadOS", "phone_device_info")

	got := h.callPhone(context.Background(), "phone_health_summary", nil)
	if !got.IsError || textOf(got) != phoneNotConnected {
		t.Fatalf("result = %+v, want %q", got, phoneNotConnected)
	}
	noCallTo(t, ipad)
}

func TestHealthToolOnlyIPadConnectedReturnsNoIOSDeviceHint(t *testing.T) {
	for _, tool := range []string{"phone_health_summary", "phone_workouts_recent", "phone_workout_detail", "phone_health_request_access"} {
		t.Run(tool, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, _, sink := primaryPhoneHub(t, "phone_device_info")
				// Remove the paired iPhone so only the iPad exists on this hub.
				h.mu.Lock()
				delete(h.phoneTools, "iphone")
				h.mu.Unlock()
				ipad := connectPhoneWithOS(t, h, "ipad", "Test iPad", "ios", "iPadOS", "phone_device_info", tool)

				start := time.Now()
				got := h.callPhone(t.Context(), tool, nil)
				if waited := time.Since(start); waited != 0 {
					t.Fatalf("waited %v, want immediate answer when only an iPad is paired", waited)
				}
				want := prompts.RenderPhoneHealthNoIOSDevice(prompts.PhoneHealthNoIOSDevice{Device: "Test iPad", Tool: tool})
				if !got.IsError || textOf(got) != want {
					t.Fatalf("result = %+v, want %q", got, want)
				}
				synctest.Wait()
				if n := sink.count("iphone", "background", "") + sink.count("ipad", "background", ""); n != 0 {
					t.Fatalf("pushes = %d, want 0", n)
				}
				noCallTo(t, ipad)
			})
		})
	}
}

func TestHealthToolConnectedIOSWithoutHealthStillReportsNotOffered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, _, sink := primaryPhoneHub(t, "phone_device_info")
		ipad := connectPhoneWithOS(t, h, "ipad", "Test iPad", "ios", "iPadOS", "phone_device_info")
		iphone := connectPhoneWithOS(t, h, "iphone", "Test iPhone", "ios", "iOS", "phone_device_info")
		h.onClientMessage(context.Background(), ipad, []byte(`{"type":"ping"}`))

		start := time.Now()
		got := h.callPhone(t.Context(), "phone_health_summary", nil)
		if waited := time.Since(start); waited != 0 {
			t.Fatalf("waited %v, want immediate not-offered answer for connected iPhone", waited)
		}
		want := prompts.RenderPhoneToolNotOffered(prompts.PhoneToolNotOffered{Device: "Test iPhone", Tool: "phone_health_summary"})
		if !got.IsError || textOf(got) != want {
			t.Fatalf("result = %+v, want %q", got, want)
		}
		synctest.Wait()
		if n := sink.count("iphone", "background", "") + sink.count("ipad", "background", ""); n != 0 {
			t.Fatalf("pushes = %d, want 0", n)
		}
		noCallTo(t, iphone)
		noCallTo(t, ipad)
	})
}

func TestNonHealthToolsStillRouteToOnlyConnectedIPad(t *testing.T) {
	for _, tool := range []string{"phone_device_info", "phone_calendar_events", "phone_location_current"} {
		t.Run(tool, func(t *testing.T) {
			h, _, _ := primaryPhoneHub(t, tool)
			h.mu.Lock()
			delete(h.phoneTools, "iphone")
			h.mu.Unlock()
			ipad := connectPhoneWithOS(t, h, "ipad", "Test iPad", "ios", "iPadOS", tool)

			done := callPhoneAsync(h, tool, `{}`)
			answerPhoneCall(t, h, ipad, tool, `{"device":"iPad"}`)
			if got := <-done; got.IsError || textOf(got) != `{"device":"iPad"}` {
				t.Fatalf("result = %+v, want iPad answer for non-health tool %s", got, tool)
			}
		})
	}
}

func TestHealthToolPrefersIOSOverAndroidWhenBothConnected(t *testing.T) {
	h, _, _ := primaryPhoneHub(t, "phone_health_summary")
	iphone := connectPhoneWithOS(t, h, "iphone", "Test iPhone", "ios", "iOS", "phone_health_summary")
	android := connectPhoneWithOS(t, h, "android", "Test Android", "android", "Android", "phone_health_summary")
	h.onClientMessage(context.Background(), android, []byte(`{"type":"ping"}`))

	if got := h.phoneClient("phone_health_summary"); got != iphone {
		t.Fatalf("phoneClient(phone_health_summary) = %v, want iPhone over Android", got)
	}
	done := callPhoneAsync(h, "phone_health_summary", `{}`)
	answerPhoneCall(t, h, iphone, "phone_health_summary", `{"source":"ios"}`)
	if got := <-done; got.IsError || textOf(got) != `{"source":"ios"}` {
		t.Fatalf("result = %+v, want iPhone answer", got)
	}
	noCallTo(t, android)

	// When only Android is connected, it still serves Health Connect tools.
	h.mu.Lock()
	delete(h.clients, iphone)
	h.mu.Unlock()
	done2 := callPhoneAsync(h, "phone_health_summary", `{}`)
	answerPhoneCall(t, h, android, "phone_health_summary", `{"source":"android"}`)
	if got := <-done2; got.IsError || textOf(got) != `{"source":"android"}` {
		t.Fatalf("result = %+v, want Android answer when iPhone is absent", got)
	}
}

func TestHealthToolSkipsIPadEvenWhenIPadIsPrimary(t *testing.T) {
	h, _, _ := primaryPhoneHub(t, "phone_health_summary")
	ipad := connectPhoneWithOS(t, h, "ipad", "Test iPad", "ios", "iPadOS", "phone_health_summary")
	iphone := connectPhoneWithOS(t, h, "iphone", "Test iPhone", "ios", "iOS", "phone_health_summary")
	choosePrimary(h, "dev_ipad", "Test iPad")

	done := callPhoneAsync(h, "phone_health_summary", `{}`)
	answerPhoneCall(t, h, iphone, "phone_health_summary", `{"days":[]}`)
	got := <-done
	if got.IsError {
		t.Fatalf("result = %+v, want iPhone answer even when primary is iPad", got)
	}
	noCallTo(t, ipad)
}

func TestPhoneToolListFiltersIPadHealthTools(t *testing.T) {
	h, _, _ := primaryPhoneHub(t, "phone_device_info")
	h.mu.Lock()
	delete(h.phoneTools, "iphone")
	h.mu.Unlock()
	connectPhoneWithOS(t, h, "ipad", "Test iPad", "ios", "iPadOS",
		"phone_device_info", "phone_health_summary", "phone_workouts_recent", "phone_workout_detail")

	listed := map[string]bool{}
	for _, tool := range h.phoneToolList() {
		listed[tool.Name] = true
	}
	if !listed["phone_device_info"] {
		t.Fatalf("expected phone_device_info from iPad to remain listed: %v", listed)
	}
	for _, forbidden := range []string{"phone_health_summary", "phone_workouts_recent", "phone_workout_detail"} {
		if listed[forbidden] {
			t.Fatalf("iPadOS health tool %s must not be advertised in phoneToolList: %v", forbidden, listed)
		}
	}
}

func TestHealthWriteQueueSkipsIPadOS(t *testing.T) {
	h, store, _ := primaryPhoneHub(t, "phone_health_write_sample")
	seedDeviceOS(h, "dev_iphone", "iOS")
	ipad := connectPhoneWithOS(t, h, "ipad", "Test iPad", "ios", "iPadOS", "phone_health_write_sample")

	got := h.callPhone(context.Background(), "phone_health_write_sample",
		json.RawMessage(`{"metric":"weight","value":70,"start":"2026-11-30T08:00:00Z","queue_if_offline":true}`))
	var receipt db.PhoneWrite
	if got.IsError || json.Unmarshal([]byte(textOf(got)), &receipt) != nil || receipt.State != "queued" {
		t.Fatalf("result = %+v, want queued receipt while iPhone is offline", got)
	}
	h.deliverPhoneWrites(context.Background())
	noCallTo(t, ipad)
	if state := store.state(receipt.ID); state != "queued" {
		t.Fatalf("write state = %s, want queued (must not deliver to iPadOS)", state)
	}

	iphone := connectPhoneWithOS(t, h, "iphone", "Test iPhone", "ios", "iOS", "phone_health_write_sample")
	delivered := make(chan struct{})
	go func() { h.deliverPhoneWrites(context.Background()); close(delivered) }()
	answerPhoneCall(t, h, iphone, "phone_health_write_sample", `{"ok":true}`)
	<-delivered
	if state := store.state(receipt.ID); state != "succeeded" {
		t.Fatalf("write state after iPhone connected = %s, want succeeded", state)
	}
	noCallTo(t, ipad)
}

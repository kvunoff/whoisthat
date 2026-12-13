package cmd

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"whoisthat-core/structs"
)

func TestReadLimitedBody(t *testing.T) {
	body := strings.Repeat("a", 10)
	got, err := readLimitedBody(strings.NewReader(body), 10)
	if err != nil {
		t.Fatalf("exact limit: %v", err)
	}
	if string(got) != body {
		t.Fatalf("body = %q, want %q", got, body)
	}
	if _, err := readLimitedBody(strings.NewReader(body+"b"), 10); err == nil {
		t.Fatal("over-limit body was accepted")
	}
}

func TestUpdateSubscriptionFallsBackFromJSONErrorObject(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "1")
	cmd, pm, msgChan := newTestCmd(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/json") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"error":"not a subscription"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("vless://uuid@example.com:443#main"))
	}))
	defer ts.Close()

	if err := cmd.DB.SaveGroup(structs.Group{Id: 1, SubscriptionUrl: ts.URL}); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}
	cmd.UpdateSubscription(structs.UpdateSubscriptionData{GroupId: 1}, pm)
	raw := waitForMessage(t, msgChan, "subscription-updated", 3*time.Second)
	var envelope struct {
		Data structs.SubscriptionUpdated `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode subscription-updated: %v", err)
	}
	if len(envelope.Data.Profiles) != 1 || envelope.Data.Profiles[0].Name != "main" {
		t.Fatalf("main URL body not imported: %+v", envelope.Data.Profiles)
	}
}

func TestOpenSubscriptionStreamsJSON(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "1")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`[{"remarks":"one","outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"example.com","port":443}]}}]}]`))
	}))
	defer ts.Close()

	src, err := openSubscription(context.Background(), structs.Group{SubscriptionUrl: ts.URL})
	if err != nil {
		t.Fatalf("openSubscription: %v", err)
	}
	defer src.Close()
	if !src.JSON || !src.Array {
		t.Fatalf("source = JSON:%v Array:%v, want streaming JSON array", src.JSON, src.Array)
	}
}

func TestUpdateSubscriptionStreamsJSONWithProgress(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "1")
	cmd, pm, msgChan := newTestCmd(t)
	body := `[{"remarks":"one","outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"one.example","port":443}]}}]},{"remarks":"two","outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"two.example","port":443}]}}]}]`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer ts.Close()

	if err := cmd.DB.SaveGroup(structs.Group{Id: 1, SubscriptionUrl: ts.URL}); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}
	cmd.UpdateSubscription(structs.UpdateSubscriptionData{GroupId: 1, Progress: true}, pm)

	progress := 0
	deadline := time.After(3 * time.Second)
	for {
		select {
		case raw := <-msgChan:
			var msg struct {
				Msg  string          `json:"msg"`
				Data json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(raw, &msg); err != nil {
				t.Fatalf("decode message: %v", err)
			}
			switch msg.Msg {
			case "subscription-progress":
				progress++
			case "subscription-updated":
				if progress == 0 {
					t.Fatal("no subscription-progress frames emitted")
				}
				var updated structs.SubscriptionUpdated
				if err := json.Unmarshal(msg.Data, &updated); err != nil {
					t.Fatalf("decode subscription-updated: %v", err)
				}
				if len(updated.Profiles) != 2 {
					t.Fatalf("profiles = %d, want 2", len(updated.Profiles))
				}
				if updated.Profiles[0].NanoID == "" {
					t.Fatal("streamed profile has no nano id")
				}
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for subscription-updated")
		}
	}
}

func TestCancelSubscriptionStopsStreaming(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "1")
	cmd, pm, msgChan := newTestCmd(t)
	if err := cmd.DB.SaveGroup(structs.Group{Id: 1, SubscriptionUrl: "http://example.invalid/sub"}); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}
	if _, err := cmd.DB.AddProfile(structs.DBAddProfileData{
		Uri: "vless://old@example.com:443", GroupId: 1, Name: "old",
	}); err != nil {
		t.Fatalf("AddProfile: %v", err)
	}

	started := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"remarks":"one","outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"one.example","port":443}]}}]},`))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(started)
		<-r.Context().Done()
	}))
	defer ts.Close()

	if _, err := cmd.DB.UpdateGroupConfig(1, "", ts.URL, nil, nil); err != nil {
		t.Fatalf("UpdateGroupConfig: %v", err)
	}

	// Guards only catch a stuck test; normal completion is signalled by done.
	const hangGuard = 30 * time.Second
	done := make(chan struct{})
	go func() {
		defer close(done)
		cmd.UpdateSubscription(structs.UpdateSubscriptionData{GroupId: 1, Progress: true}, pm)
	}()
	// LIFO: run before ts.Close, otherwise an early Fatal can wait on the
	// handler forever.
	defer func() {
		select {
		case <-done:
			return
		default:
		}
		cmd.CancelSubscription(structs.CancelSubscriptionData{GroupId: 1})
		select {
		case <-done:
		case <-time.After(hangGuard):
			// The run may have registered after the cancel above. Drop the
			// connection so ts.Close cannot wait on the handler.
			ts.CloseClientConnections()
			t.Errorf("subscription update goroutine did not return after cancel")
		}
	}()

	select {
	case <-started:
	case <-done:
		t.Fatal("subscription update returned before the stream started")
	case <-time.After(hangGuard):
		t.Fatal("stream did not start")
	}
	cmd.CancelSubscription(structs.CancelSubscriptionData{GroupId: 1})

	select {
	case <-done:
	case <-time.After(hangGuard):
		t.Fatal("subscription update did not stop after cancel")
	}

	// done closes after sendCancelled, so the terminal frame is already queued.
	// The timeout only guards against a missing frame.
	deadline := time.After(hangGuard)
	for {
		select {
		case raw := <-msgChan:
			var msg struct {
				Msg  string          `json:"msg"`
				Data json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(raw, &msg); err != nil {
				t.Fatalf("decode message: %v", err)
			}
			if msg.Msg != "subscription-updated" {
				continue
			}
			var updated structs.SubscriptionUpdated
			if err := json.Unmarshal(msg.Data, &updated); err != nil {
				t.Fatalf("decode subscription-updated: %v", err)
			}
			if !updated.Cancelled {
				t.Fatal("cancel did not produce a cancelled terminal frame")
			}
			if len(updated.Profiles) != 1 || updated.Profiles[0].Name != "old" {
				t.Fatalf("old group changed after cancel: %+v", updated.Profiles)
			}
			return
		case <-deadline:
			t.Fatal("timed out waiting for cancelled subscription-updated")
		}
	}
}

func TestStreamCounterLimit(t *testing.T) {
	counter := &streamCounter{r: strings.NewReader(strings.Repeat("a", 20)), limit: 10}
	if _, err := io.Copy(io.Discard, counter); err == nil {
		t.Fatal("stream over the limit was accepted")
	}
}

func TestUpdateSubscriptionSkipsOversizedConfig(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "1")
	cmd, pm, msgChan := newTestCmd(t)
	big := `{"remarks":"` + strings.Repeat("x", maxProfileConfigBytes) + `","outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"big.example","port":443}]}}]}`
	good := `{"remarks":"small","outbounds":[{"protocol":"vless","settings":{"vnext":[{"address":"small.example","port":443}]}}]}`
	body := "[" + big + "," + good + "]"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer ts.Close()

	if err := cmd.DB.SaveGroup(structs.Group{Id: 1, SubscriptionUrl: ts.URL}); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}
	cmd.UpdateSubscription(structs.UpdateSubscriptionData{GroupId: 1}, pm)
	raw := waitForMessage(t, msgChan, "subscription-updated", 5*time.Second)
	var envelope struct {
		Data structs.SubscriptionUpdated `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode subscription-updated: %v", err)
	}
	if len(envelope.Data.Profiles) != 1 || envelope.Data.Profiles[0].Name != "small" {
		t.Fatalf("oversized config was not skipped: %+v", envelope.Data.Profiles)
	}
}

// TestUpdateSubscriptionStopsTrickleAtTotalDeadline exercises the overall
// subscription budget. The provider sends one byte at a time, so the 60s idle
// watchdog never fires; only subTotalTimeout can stop it.
func TestUpdateSubscriptionStopsTrickleAtTotalDeadline(t *testing.T) {
	t.Setenv("WHOISTHAT_TEST_MODE", "1")
	cmd, pm, msgChan := newTestCmd(t)

	oldTimeout := subTotalTimeout
	subTotalTimeout = 200 * time.Millisecond
	t.Cleanup(func() { subTotalTimeout = oldTimeout })

	stop := make(chan struct{})
	trickle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-r.Context().Done():
				return
			case <-ticker.C:
				if _, err := w.Write([]byte("v")); err != nil {
					return
				}
				if flusher, ok := w.(http.Flusher); ok {
					flusher.Flush()
				}
			}
		}
	}))
	t.Cleanup(func() {
		close(stop)
		trickle.Close()
	})

	if err := cmd.DB.SaveGroup(structs.Group{Id: 1, SubscriptionUrl: trickle.URL}); err != nil {
		t.Fatalf("SaveGroup: %v", err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		cmd.UpdateSubscription(structs.UpdateSubscriptionData{GroupId: 1}, pm)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("refresh did not stop at subTotalTimeout")
	}

	raw := waitForMessage(t, msgChan, "warn", 2*time.Second)
	var envelope struct {
		Data structs.Warning `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		t.Fatalf("decode warn: %v", err)
	}
	if envelope.Data.Key != "update-subscription-failed" {
		t.Fatalf("warn key = %q, want update-subscription-failed", envelope.Data.Key)
	}

	// The deadline must release the global mutex: a second refresh has to run.
	subTotalTimeout = oldTimeout
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("vless://uuid@example.com:443#ok"))
	}))
	defer good.Close()
	if _, err := cmd.DB.UpdateGroupConfig(1, "", good.URL, nil, nil); err != nil {
		t.Fatalf("UpdateGroupConfig: %v", err)
	}

	done = make(chan struct{})
	go func() {
		defer close(done)
		cmd.UpdateSubscription(structs.UpdateSubscriptionData{GroupId: 1}, pm)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("subscription mutex was not released after the deadline")
	}
}

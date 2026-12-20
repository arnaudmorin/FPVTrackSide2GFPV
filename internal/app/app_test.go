package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func newTestService(t *testing.T) (*Service, http.Handler, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := NewService(dir, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, Handler(s, "127.0.0.1:8099"), dir
}

func do(t *testing.T, h http.Handler, method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = "localhost:8099"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestGuard(t *testing.T) {
	_, h, _ := newTestService(t)
	if w := do(t, h, "GET", "/", "", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "GFPV Link") {
		t.Errorf("page: %d", w.Code)
	}
	if w := do(t, h, "GET", "/api/status", "", nil); !strings.Contains(w.Body.String(), `"log":[]`) || !strings.Contains(w.Body.String(), `"missing":[`) {
		t.Errorf("status lists must be arrays for the page: %s", w.Body)
	}
	// DNS rebinding: a page served from evil.example resolving to 127.0.0.1.
	if w := do(t, h, "GET", "/api/config", "", map[string]string{"Host": "evil.example:8099"}); w.Code != http.StatusMisdirectedRequest {
		t.Errorf("foreign Host: %d", w.Code)
	}
	cfg := `{"fpvt_url":"x:8080","event":"cup","token":"t"}`
	if w := do(t, h, "PUT", "/api/config", cfg, map[string]string{"Origin": "https://evil.example"}); w.Code != 403 {
		t.Errorf("cross-site PUT: %d", w.Code)
	}
	// A plain form post can't be sent cross-site without a preflight once JSON is required.
	if w := do(t, h, "POST", "/api/stop", "a=b", map[string]string{"Content-Type": "application/x-www-form-urlencoded"}); w.Code != 415 {
		t.Errorf("form post: %d", w.Code)
	}
	if w := do(t, h, "PUT", "/api/config", cfg, map[string]string{"Origin": "http://localhost:8099"}); w.Code != 200 {
		t.Errorf("same-origin PUT: %d %s", w.Code, w.Body)
	}
}

func TestConfigTokenNeverSentBack(t *testing.T) {
	s, h, dir := newTestService(t)
	w := do(t, h, "PUT", "/api/config", `{"fpvt_url":"192.168.1.20","event":"cup-r3","token":"s3cret"}`, nil)
	if w.Code != 200 || strings.Contains(w.Body.String(), "s3cret") {
		t.Fatalf("PUT: %d %s", w.Code, w.Body)
	}
	var pub map[string]any
	json.Unmarshal(do(t, h, "GET", "/api/config", "", nil).Body.Bytes(), &pub)
	if pub["has_token"] != true || pub["fpvt_url"] != "http://192.168.1.20:8080" || pub["server"] != "https://link.gfpv.fr" {
		t.Errorf("config: %v", pub)
	}
	// Saving without a token keeps the saved one.
	do(t, h, "PUT", "/api/config", `{"fpvt_url":"192.168.1.21","event":"cup-r3"}`, nil)
	if s.Config().Token != "s3cret" {
		t.Error("empty token must keep the saved one")
	}
	// Another race day: the old token must not follow.
	do(t, h, "PUT", "/api/config", `{"fpvt_url":"192.168.1.21","event":"other-day"}`, nil)
	if s.Config().Token != "" {
		t.Error("changing the event must drop the old token")
	}
	fi, err := os.Stat(dir + "/config.json")
	if err != nil || (fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/') {
		t.Errorf("config file mode: %v %v", fi.Mode(), err)
	}
}

func TestServerCanBeChanged(t *testing.T) {
	s, h, _ := newTestService(t)
	do(t, h, "PUT", "/api/config", `{"fpvt_url":"192.168.1.20","server":"http://127.0.0.1:18080","event":"cup","token":"t"}`, nil)
	w := do(t, h, "PUT", "/api/config", `{"fpvt_url":"192.168.1.20","server":"link.gfpv.fr","event":"cup"}`, nil)
	if w.Code != 200 || s.Config().Server != "https://link.gfpv.fr" || s.Config().Token != "t" {
		t.Errorf("change server: %d %s, token kept %v", w.Code, w.Body, s.Config().Token == "t")
	}
}

func TestConfigValidation(t *testing.T) {
	_, h, _ := newTestService(t)
	for _, body := range []string{
		`{"fpvt_url":"ftp://x","event":"a"}`,
		`{"event":"a b"}`,
		`{"interval_seconds":0.5}`,
		`{"interval_seconds":120}`,
		`{"consecutive_laps":-1}`,
		`{"consecutive_laps":50}`,
	} {
		if w := do(t, h, "PUT", "/api/config", body, nil); w.Code != 400 {
			t.Errorf("%s: %d", body, w.Code)
		}
	}
	if w := do(t, h, "POST", "/api/start", "{}", nil); w.Code != 400 || !strings.Contains(w.Body.String(), "fill in") {
		t.Errorf("start without settings: %d %s", w.Code, w.Body)
	}
}

func TestStartPublishesAndReports(t *testing.T) {
	meeting, err := os.ReadFile("../bridge/testdata/meeting.json")
	if err != nil {
		t.Fatal(err)
	}
	fpvt := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(meeting) }))
	defer fpvt.Close()
	pushes := make(chan string, 10)
	gfpv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v2/health":
			w.Write([]byte(`{"protocol":2}`))
		case r.Method == "PUT" && r.URL.Path == "/api/v2/events/cup-r3/snapshot":
			b, _ := io.ReadAll(r.Body)
			pushes <- r.Header.Get("Authorization") + " " + string(b[:20])
			w.Write([]byte(`{"ok":true,"revision":4}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer gfpv.Close()

	s, h, dir := newTestService(t)
	body, _ := json.Marshal(Config{FPVTURL: fpvt.URL, Server: gfpv.URL, Event: "cup-r3", Token: "tok", IntervalSeconds: 1})
	if w := do(t, h, "PUT", "/api/config", string(body), nil); w.Code != 200 {
		t.Fatalf("config: %d %s", w.Code, w.Body)
	}
	if w := do(t, h, "POST", "/api/start", "{}", nil); w.Code != 200 {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	select {
	case p := <-pushes:
		if !strings.HasPrefix(p, "Bearer tok {") {
			t.Errorf("push: %q", p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nothing published")
	}

	var st Status
	for i := 0; i < 50; i++ {
		json.Unmarshal(do(t, h, "GET", "/api/status", "", nil).Body.Bytes(), &st)
		if st.GFPV.Revision == 4 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !st.Running || st.FPVT.State != "ok" || st.FPVT.Event != "GFPV Cup R3" || st.GFPV.State != "ok" || st.GFPV.Revision != 4 {
		t.Errorf("status: %+v", st)
	}
	if st.PublicURL != gfpv.URL+"/e/cup-r3" {
		t.Errorf("public url: %q", st.PublicURL)
	}
	snap := do(t, h, "GET", "/api/snapshot", "", nil).Body.String()
	if !strings.Contains(snap, `"callsign":"Alpha"`) {
		t.Errorf("snapshot: %.200s", snap)
	}
	if _, err := os.Stat(dir + "/ids-cup-r3.json"); err != nil {
		t.Errorf("ids not saved: %v", err)
	}

	// Stopping is remembered; a new service doesn't resume.
	do(t, h, "POST", "/api/stop", "{}", nil)
	if s.Status().Running || s.Config().Enabled {
		t.Error("still running after stop")
	}
}

func TestResumeOnRestart(t *testing.T) {
	dir := t.TempDir()
	saveConfig(dir+"/config.json", Config{FPVTURL: "http://127.0.0.1:1", Server: "http://127.0.0.1:1", Event: "x", Token: "t", IntervalSeconds: 3, Enabled: true})
	s, _ := NewService(dir, "test", nil)
	defer s.Close()
	if !s.Status().Running {
		t.Error("publishing must resume when it was on")
	}
	s.Close()
	if !s.Config().Enabled {
		t.Error("closing the app must not switch publishing off for next time")
	}
}

func TestNormURL(t *testing.T) {
	for in, want := range map[string]string{
		"192.168.1.20":           "http://192.168.1.20:8080",
		"192.168.1.20:9000":      "http://192.168.1.20:9000",
		"http://race-pc:8080/":   "http://race-pc:8080",
		" https://link.gfpv.fr ": "https://link.gfpv.fr",
	} {
		if got := normURL(in, "http", "8080"); got != want {
			t.Errorf("normURL(%q) = %q, want %q", in, got, want)
		}
	}
	// The GFPV Link server: https unless told otherwise, no port added.
	c := Config{Server: "link.gfpv.fr"}
	c.Normalize()
	if c.Server != "https://link.gfpv.fr" {
		t.Errorf("server: %q", c.Server)
	}
	c = Config{Server: "http://192.168.1.5:8080/"}
	c.Normalize()
	if c.Server != "http://192.168.1.5:8080" {
		t.Errorf("server: %q", c.Server)
	}
}

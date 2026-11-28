package service

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mhsanaei/3x-ui/v3/internal/clashsub"
	"github.com/mhsanaei/3x-ui/v3/internal/config"
	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func requireMihomoForImport(t *testing.T) {
	t.Helper()
	p := os.Getenv("XUI_MIHOMO_BIN")
	if p == "" {
		name := "mihomo"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		p = filepath.Join(config.GetBinFolderPath(), name)
	}
	if _, err := os.Stat(p); err != nil {
		t.Skipf("Mihomo binary unavailable at %s", p)
	}
}

type nativeImportRow struct {
	Tag      string
	Protocol string
	Settings clashsub.Settings
}

func TestOutboundClashImportPreviewRefreshAndFailurePreservesSnapshot(t *testing.T) {
	requireMihomoForImport(t)
	setupSettingTestDB(t)
	var rev, requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/sub":
			http.Redirect(w, r, "/files/sub.yaml", http.StatusFound)
		case "/files/sub.yaml":
			doc := `proxy-providers:
  mirrors:
    type: http
    url: nodes
    header: {X-Fixture: ["one"]}
proxies:
  - {name: Same, type: socks5, server: 127.0.0.1, port: 10001}
`
			if rev.Load() == 4 {
				doc = "<html>invalid subscription</html>"
			}
			fmt.Fprint(w, doc)
		case "/files/nodes":
			requests.Add(1)
			if r.Header.Get("X-Fixture") != "one" {
				t.Error("lost provider header")
			}
			if rev.Load() == 3 {
				http.Error(w, "fixture unavailable", http.StatusServiceUnavailable)
				return
			}
			doc := `proxies:
  - {name: Same, type: snell, server: 127.0.0.1, port: 10002, psk: fixture, version: 3}
  - {name: Same, type: socks5, server: 127.0.0.1, port: 10003, username: old, password: fixture}
`
			if rev.Load() == 1 {
				doc = `proxies:
  - {name: Same, type: socks5, server: 127.0.0.1, port: 10003, username: renewed, password: renewed}
  - {name: Same, type: socks5, server: 127.0.0.1, port: 10004}
`
			}
			if rev.Load() == 2 {
				doc += "  - {name: bad, type: unknown-fixture, server: 127.0.0.1, port: 10100, password: DO-NOT-LOG-ME}\n"
			}
			fmt.Fprint(w, doc)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	svc := &OutboundSubscriptionService{}
	preview, err := svc.Preview(server.URL+"/sub", "", true, false)
	if err != nil || len(preview) != 3 {
		t.Fatalf("preview count %d: %v", len(preview), err)
	}
	s, err := svc.Create("fixture", server.URL+"/sub", "pool-", "", true, 600, true, false, false)
	if err != nil {
		t.Fatal(err)
	}
	refresh := func() (*model.OutboundSubscription, []nativeImportRow) {
		t.Helper()
		if _, err := svc.Refresh(s.Id); err != nil {
			t.Fatal(err)
		}
		row, err := svc.Get(s.Id)
		if err != nil {
			t.Fatal(err)
		}
		var nodes []nativeImportRow
		if err := json.Unmarshal([]byte(row.LastFetchedOutbounds), &nodes); err != nil {
			t.Fatal(err)
		}
		return row, nodes
	}
	before, first := refresh()
	if len(first) != 3 || first[1].Protocol != clashsub.Protocol || first[1].Settings.Provider != "mirrors" || first[1].Settings.Proxy["type"] != "snell" {
		t.Fatalf("incomplete native subscription (%d rows)", len(first))
	}
	var initialTags []string
	for _, row := range first {
		if row.Settings.DisplayName != "Same" || slices.Contains(initialTags, row.Tag) {
			t.Fatal("original names or independent tags lost")
		}
		initialTags = append(initialTags, row.Tag)
	}
	rev.Store(1)
	current, second := refresh()
	if len(second) != 3 || second[0].Tag != first[0].Tag || second[1].Tag != first[2].Tag || slices.Contains(initialTags, second[2].Tag) {
		t.Fatal("rotation, insertion or deletion inherited the wrong identity")
	}
	if before.LinkIdentities == current.LinkIdentities || second[1].Settings.Proxy["username"] != "renewed" {
		t.Fatal("new candidate was not stored")
	}
	for _, revision := range []int32{2, 3, 4} {
		rev.Store(revision)
		if _, err := svc.Refresh(s.Id); err == nil {
			t.Fatalf("revision %d succeeded", revision)
		}
		row, err := svc.Get(s.Id)
		if err != nil || row.LastFetchedOutbounds != current.LastFetchedOutbounds || row.LinkIdentities != current.LinkIdentities || row.LastError == "" || strings.Contains(row.LastError, "DO-NOT-LOG-ME") {
			t.Fatalf("revision %d lost the previous snapshot or its sanitized diagnostic", revision)
		}
	}
	if requests.Load() != 5 {
		t.Fatalf("provider requests = %d", requests.Load())
	}
	tags, err := svc.AllActiveOutboundTags()
	if err != nil || !slices.Contains(tags, second[0].Tag) || !slices.Contains(tags, second[1].Tag) || slices.Contains(tags, first[1].Tag) {
		t.Fatal("active outbounds differ from the latest successful snapshot")
	}
	if err := database.GetDB().Model(&model.OutboundSubscription{}).Where("id = ?", s.Id).UpdateColumn("allow_private", false).Error; err != nil {
		t.Fatal(err)
	}
	tags, err = svc.AllActiveOutboundTags()
	if err != nil || slices.Contains(tags, second[0].Tag) {
		t.Fatal("private nodes survived disabling allowPrivate")
	}
}

func TestClashTargetPolicy(t *testing.T) {
	cases := []struct {
		node           map[string]any
		allow, blocked bool
	}{
		{map[string]any{"server": "127.0.0.1", "port": 9090}, false, true},
		{map[string]any{"server": "127.0.0.1", "port": 9090}, true, false},
		{map[string]any{"server": "1.1.1.1", "ports": "8000,9990-10010"}, true, true},
		{map[string]any{"peers": []any{map[string]any{"server": "localhost"}}}, false, true},
		{map[string]any{"peers": []any{"tcp://127.0.0.1:80"}}, false, true},
		{map[string]any{"ports": "[13]/[9999-10001]"}, true, true},
		{map[string]any{"type": "hysteria", "ports": strings.Repeat("123,", 30) + "10000"}, true, true},
		{map[string]any{"server": 127001}, false, true},
		{map[string]any{"ws-opts": map[string]any{"headers": map[string]any{"Port": "10000", "Server": "localhost"}}}, false, false},
		{map[string]any{"REALM_opts": map[string]any{"SERVER_Url": "https://localhost/realm"}}, false, true},
		{map[string]any{"control-url": "https://[::1]:10000/state"}, true, true},
	}
	for i, c := range cases {
		if got := refusedNativeTarget(c.node, c.allow, []string{"10000"}); (got != "") != c.blocked {
			t.Errorf("case %d refused=%t want %t", i, got != "", c.blocked)
		}
	}
}

func TestOutboundClashConcurrentRefreshAndProviderBudget(t *testing.T) {
	requireMihomoForImport(t)
	setupSettingTestDB(t)
	var mode atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/fixture.yaml":
			if mode.Load() == 2 {
				fmt.Fprint(w, "proxy-providers: {one: {type: http, url: child}, two: {type: file, path: child}}")
				return
			}
			label := "current"
			if mode.CompareAndSwap(1, 0) {
				close(entered)
				<-release
				label = "stale"
			}
			fmt.Fprintf(w, "proxies: [{name: %s, type: socks5, server: 127.0.0.1, port: 12001}]", label)
		case "/child":
			fmt.Fprint(w, "proxies: [{name: sample, type: socks5, server: 127.0.0.1, port: 12002}]\n#")
			fmt.Fprint(w, strings.Repeat("x", int(maxOutboundSubscriptionBytes/2)))
		}
	}))
	t.Cleanup(server.Close)
	svc := NewOutboundSubscriptionService()
	sub, err := svc.Create("fixture", server.URL+"/fixture.yaml", "sub-", "", true, 600, true, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.Refresh(sub.Id); err != nil {
		t.Fatal(err)
	}
	mode.Store(1)
	done := make(chan error, 1)
	go func() { _, err := svc.Refresh(sub.Id); done <- err }()
	<-entered
	_, freshErr := svc.Refresh(sub.Id)
	close(release)
	if freshErr != nil {
		t.Fatal(freshErr)
	}
	if err = <-done; err == nil {
		t.Fatal("stale overlapping fetch reported success")
	}
	latest, err := svc.Get(sub.Id)
	if err != nil || strings.Contains(latest.LastFetchedOutbounds, "stale") {
		t.Fatal("old refresh replaced the latest identical snapshot")
	}
	mode.Store(2)
	if _, err = svc.Refresh(sub.Id); err == nil || !strings.Contains(err.Error(), "size limit") {
		t.Fatalf("combined provider size: %v", err)
	}
	row, err := svc.Get(sub.Id)
	if err != nil || row.LastFetchedOutbounds != latest.LastFetchedOutbounds || row.FetchRevision != latest.FetchRevision {
		t.Fatal("over-budget provider set replaced the last accepted snapshot")
	}
}

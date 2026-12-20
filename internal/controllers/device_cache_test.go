package controllers

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/blkhole-sh/blkhole/internal/cache"
	schema "github.com/blkhole-sh/blkhole/internal/db"
	"github.com/blkhole-sh/blkhole/internal/model"
	"github.com/blkhole-sh/blkhole/internal/repos"
	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/miekg/dns"
)

func TestDeviceCacheAfterDeviceAndUserMutations(t *testing.T) {
	db, err := schema.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := schema.Init(db); err != nil {
		t.Fatal(err)
	}
	users, devices, schedules := repos.NewUserRepo(db), repos.NewDeviceRepo(db), repos.NewScheduleRepo(db)
	owner := &model.User{Name: "Owner", Email: "owner@example.test", PasswordHash: "hashed"}
	if err := users.Create(owner); err != nil {
		t.Fatal(err)
	}
	old := &model.Device{Name: "Existing", Hash: "existing", OS: model.Linux, UserID: owner.ID}
	if err := devices.Create(old); err != nil {
		t.Fatal(err)
	}
	deviceCache := cache.NewDeviceCache()
	blocker := services.NewContentBlocker(devices, repos.NewRuleRepo(db), schedules, repos.NewDomainRepo(db), deviceCache)
	if err := blocker.Init(); err != nil {
		t.Fatal(err)
	}

	// Only recognized devices should reach this local upstream.
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	upstream := &dns.Server{PacketConn: conn, NotifyStartedFunc: func() { close(ready) }, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, q *dns.Msg) {
		_ = w.WriteMsg(new(dns.Msg).SetReply(q))
	})}
	go func() {
		if err := upstream.ActivateAndServe(); err != nil {
			t.Errorf("upstream: %v", err)
		}
	}()
	<-ready
	t.Cleanup(func() { _ = upstream.Shutdown() })
	resolver := services.NewResolver(blocker, cache.NewStatsCache(deviceCache), deviceCache, conn.LocalAddr().String(), nil, services.BlockIPs{})
	checkDNS := func(hash string, want int) {
		t.Helper()
		q := new(dns.Msg).SetQuestion("example.org.", dns.TypeA)
		response, err := resolver.Resolve(q, hash)
		if err != nil {
			t.Fatal(err)
		}
		if response.Rcode != want {
			t.Errorf("DNS for %s: got %s, want %s", hash, dns.RcodeToString[response.Rcode], dns.RcodeToString[want])
		}
	}
	crypto, auth := &MockCryptoService{}, mockAuth(owner.ID)
	dc := NewDeviceController("dns.example", devices, blocker, schedules, crypto, auth)
	uc := NewUserController(users, blocker, auth, crypto, true)

	w := httptest.NewRecorder()
	dc.Create(w, httptest.NewRequest(http.MethodPut, "/api/devices", strings.NewReader(`{"name":"New","os":"Linux"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	var created model.DeviceDTO
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Hash == "" {
		t.Fatal("missing created device hash")
	}
	checkDNS(created.Hash, dns.RcodeSuccess)

	w = httptest.NewRecorder()
	dc.Delete(w, withParam(httptest.NewRequest(http.MethodDelete, "/api/devices/1", nil), "id", strconv.Itoa(old.ID)))
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete device: %d %s", w.Code, w.Body.String())
	}
	checkDNS(old.Hash, dns.RcodeRefused)
	checkDNS(created.Hash, dns.RcodeSuccess)

	w = httptest.NewRecorder()
	uc.Delete(w, withParam(httptest.NewRequest(http.MethodDelete, "/api/users/1", nil), "id", strconv.Itoa(owner.ID)))
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete user: %d %s", w.Code, w.Body.String())
	}
	checkDNS(created.Hash, dns.RcodeRefused)
}

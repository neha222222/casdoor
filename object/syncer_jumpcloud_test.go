package object

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func newJumpCloud(t *testing.T, users int, throttle int, failPath string) (*JumpCloudSyncerProvider, *int) {
	requests := 0
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("x-api-key") != "key" || r.Header.Get("x-org-id") != "org-1" {
			w.WriteHeader(401)
			return
		}
		if throttle > 0 {
			throttle--
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(429)
			return
		}
		if failPath != "" && strings.Contains(r.URL.Path, failPath) {
			w.WriteHeader(500)
			return
		}
		skip, _ := strconv.Atoi(r.URL.Query().Get("skip"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		var all []map[string]any
		switch {
		case r.URL.Path == "/api/systemusers":
			for i := 0; i < users; i++ {
				all = append(all, map[string]any{"_id": fmt.Sprint("u", i), "username": fmt.Sprint("name", i), "firstname": "A", "lastname": "B", "suspended": i == 1, "state": map[bool]string{true: "SUSPENDED", false: "ACTIVATED"}[i == 2],
					"phoneNumbers": []map[string]string{{"type": "work", "number": "1"}, {"type": "mobile", "number": "2"}},
					"addresses":    []map[string]string{{"type": "home", "locality": "Pune"}, {"type": "work", "locality": "Delhi", "country": "IN"}}})
			}
		case r.URL.Path == "/api/v2/usergroups":
			all = []map[string]any{{"id": "g1", "name": "Eng / Core"}, {"id": "g2", "name": "Ops"}}
		case r.URL.Path == "/api/v2/usergroups/g1/membership":
			for i := 0; i < 150; i++ {
				all = append(all, map[string]any{"id": fmt.Sprint("u", i), "type": "user"})
			}
		case r.URL.Path == "/api/v2/usergroups/g2/membership":
			all = []map[string]any{{"id": "u0", "type": "user"}}
		case r.URL.Path == "/api/v2/users/u0/memberof":
			all = []map[string]any{{"id": "g1", "type": "user_group"}, {"id": "x", "type": "system"}}
		}
		if skip > len(all) {
			skip = len(all)
		}
		end := min(skip+limit, len(all))
		page := append([]map[string]any{}, all[skip:end]...)
		if r.URL.Path == "/api/systemusers" {
			json.NewEncoder(w).Encode(map[string]any{"results": page, "totalCount": len(all)})
			return
		}
		json.NewEncoder(w).Encode(page)
	}))
	http.DefaultTransport = server.Client().Transport
	t.Cleanup(server.Close)
	return &JumpCloudSyncerProvider{Syncer: &Syncer{Organization: "acme", Host: server.URL, User: "org-1", Password: "key"}}, &requests
}

func TestUsersPagesAndGroups(t *testing.T) {
	p, requests := newJumpCloud(t, 250, 0, "")
	users, err := p.GetOriginalUsers()
	if err != nil || len(users) != 250 {
		t.Fatal(err, len(users))
	}
	if g := users[0].Groups; len(g) != 2 || g[0] != "acme/g1" || g[1] != "acme/g2" {
		t.Fatal(g)
	}
	if len(users[149].Groups) != 1 || len(users[150].Groups) != 0 {
		t.Fatal("second membership page was not read")
	}
	if !users[1].IsForbidden || !users[2].IsForbidden || users[3].IsForbidden {
		t.Fatal("status")
	}
	if users[0].Phone != "2" || strings.Join(users[0].Address, ",") != "Delhi,IN" || users[0].DisplayName != "A B" {
		t.Fatalf("%+v", users[0])
	}
	if *requests != 7 {
		t.Fatal("requests", *requests)
	}
}

func TestExactPageBoundary(t *testing.T) {
	p, _ := newJumpCloud(t, 200, 0, "")
	if users, err := p.GetOriginalUsers(); err != nil || len(users) != 200 {
		t.Fatal(err, len(users))
	}
}

func TestThrottle(t *testing.T) {
	p, _ := newJumpCloud(t, 5, 3, "")
	if err := p.TestConnection(); err != nil {
		t.Fatal(err)
	}
	p, requests := newJumpCloud(t, 5, 99, "")
	if err := p.TestConnection(); err == nil || *requests != 4 {
		t.Fatal(err, *requests)
	}
	if getJumpCloudRetryDelay("9999", 0) != jumpCloudMaxWait || getJumpCloudRetryDelay("", 2) != 4*time.Second {
		t.Fatal("delay")
	}
}

func TestPartialMembershipFails(t *testing.T) {
	p, _ := newJumpCloud(t, 5, 0, "g2/membership")
	if users, err := p.GetOriginalUsers(); err == nil || users != nil {
		t.Fatal("must not return users without their groups")
	}
}

func TestGroupsAndAuth(t *testing.T) {
	p, _ := newJumpCloud(t, 1, 0, "")
	groups, err := p.GetOriginalGroups()
	if err != nil || len(groups) != 2 || groups[0].Name != "g1" || groups[0].DisplayName != "Eng / Core" {
		t.Fatal(err)
	}
	if ids, err := p.GetOriginalUserGroups("u0"); err != nil || len(ids) != 1 || ids[0] != "g1" {
		t.Fatal(ids, err)
	}
	p.Syncer.Password = "bad"
	if p.TestConnection() == nil {
		t.Fatal("bad key")
	}
	p.Syncer.Password = ""
	if p.TestConnection() == nil {
		t.Fatal("no key")
	}
}

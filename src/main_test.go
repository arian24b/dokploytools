package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMergeEnv(t *testing.T) {
	got := mergeEnv("A=1\nB=2", []string{"B=3", "C=4"}, []string{"A"})
	if got != "B=3\nC=4" {
		t.Fatalf("got %q", got)
	}
}

func TestSeal(t *testing.T) {
	t.Setenv("DOKPLOYTOOLS_PASSPHRASE", "pw")
	s := seal("secret")
	if !strings.HasPrefix(s, "enc:") {
		t.Fatal("not sealed")
	}
	if k, err := unseal(s); err != nil || k != "secret" {
		t.Fatalf("roundtrip %q %v", k, err)
	}
	t.Setenv("DOKPLOYTOOLS_PASSPHRASE", "bad")
	if _, err := unseal(s); err == nil {
		t.Fatal("wrong passphrase accepted")
	}
}

// mock Dokploy: new project with an environment; deploy must create compose, set git source, add domain, deploy.
func TestDeployFlow(t *testing.T) {
	var calls []string
	bodies := map[string]obj{}
	composeMade, projMade := false, false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ep := strings.TrimPrefix(r.URL.Path, "/api/")
		calls = append(calls, ep)
		var b obj
		bb, _ := io.ReadAll(r.Body)
		json.Unmarshal(bb, &b)
		bodies[ep] = b
		if r.Header.Get("x-api-key") != "k" {
			w.WriteHeader(401)
			return
		}
		switch ep {
		case "project.all":
			if !projMade {
				w.Write([]byte(`[]`))
				return
			}
			comp := `[]`
			if composeMade {
				comp = `[{"composeId":"c1","name":"app","composeStatus":"idle"}]`
			}
			w.Write([]byte(`[{"projectId":"p1","name":"app","environments":[{"environmentId":"e1","name":"production","compose":` + comp + `}]}]`))
		case "project.create":
			projMade = true
			w.Write([]byte(`{}`))
		case "compose.create":
			composeMade = true
			w.Write([]byte(`{"composeId":"c1"}`))
		case "compose.one":
			w.Write([]byte(`{"composeId":"c1","env":"","domains":[]}`))
		default:
			w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	p := Panel{"t", srv.URL, "k"}
	_, f := parse([]string{"--repo", "https://github.com/x/app.git", "--set", "A=1", "--domain", "a.example.com", "--service", "web", "--port", "80"})
	jsonOut = true
	defer func() { jsonOut, jsonRows = false, nil }()
	if err := cmdDeploy(p, f); err != nil {
		t.Fatal(err)
	}
	if u := bodies["compose.update"]; u["customGitUrl"] != "https://github.com/x/app.git" || u["env"] != "A=1" || u["sourceType"] != "git" {
		t.Fatalf("compose.update body %v", u)
	}
	if d := bodies["domain.create"]; d["composeId"] != "c1" || d["serviceName"] != "web" || d["certificateType"] != "letsencrypt" {
		t.Fatalf("domain.create body %v", d)
	}
	if bodies["compose.deploy"]["composeId"] != "c1" {
		t.Fatalf("deploy not called: %v", calls)
	}
	if bodies["project.create"]["name"] != "app" {
		t.Fatalf("project name %v", bodies["project.create"])
	}
}

func TestHelpDocs(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range docs {
		if seen[d.name] {
			t.Fatalf("duplicate doc %q", d.name)
		}
		seen[d.name] = true
		if !hasPrefix(strings.Fields(d.name), strings.Fields(d.name)[:1]) {
			t.Fatalf("prefix match broken for %q", d.name)
		}
	}
	if got := colorJSON(obj{"a": []any{1.0, true, nil, "x"}}, 0); !strings.Contains(got, `"a"`) {
		t.Fatalf("colorJSON lost data: %s", got)
	}
}

func TestMCPConfig(t *testing.T) {
	config, err := mcpConfig([]Panel{{"prod", "https://panel.example:8443/dashboard/", "private"}, {"local", "http://localhost:3000", "key"}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(config)
	if err != nil || string(b) != `{"mcpServers":{"dokploy-local":{"type":"http","url":"http://localhost:3000/api/mcp"},"dokploy-prod":{"type":"http","url":"https://panel.example:8443/api/mcp"}}}` {
		t.Fatalf("unexpected client config: %s (%v)", b, err)
	}
	for _, raw := range []string{"http://panel.example", "https://user:pass@panel.example", "https://panel.example?token=key", "https://", "file:///tmp/x"} {
		if _, err := mcpConfig([]Panel{{"bad", raw, "secret"}}); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("unsafe URL accepted or secret exposed: %v", err)
		}
	}
}

func TestAgentMetrics(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("x-api-key") != "test-key" {
			t.Errorf("unexpected request %s", r.Method)
		}
		switch r.URL.Path {
		case "/api/server.getAgentMetrics":
			if r.URL.RawQuery != "range=1h" {
				t.Errorf("query %v", r.URL.Query())
			}
			io.WriteString(w, `{"enabled":true,"points":[{},{"cpu":15,"memUsed":3,"memTotal":4,"diskUsed":10,"diskTotal":50}]}`)
		case "/api/project.all":
			io.WriteString(w, `[{"name":"demo","applications":[{"name":"api","applicationId":"svc","appName":"demo-api"}]}]`)
		case "/api/server.getAgentContainerMetrics":
			if r.URL.RawQuery != "appName=demo-api&range=1h&serviceId=svc" {
				t.Errorf("query %v", r.URL.Query())
			}
			io.WriteString(w, `{"enabled":true,"points":[{"cpu":12}]}`)
		default:
			t.Errorf("unexpected route %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	p := Panel{"prod", srv.URL, "test-key"}
	pt, err := lastMetric(p)
	if err != nil || num(pt["memUsed"]) != 75 || num(pt["diskUsed"]) != 20 || num(pt["cpu"]) != 15 {
		t.Fatalf("bad metrics %v: %v", pt, err)
	}
	jsonOut = true
	defer func() { jsonOut, jsonRows = false, nil }()
	if err := containerStats(p); err != nil || len(jsonRows) != 1 || !strings.Contains(compact(jsonRows[0]), "12") {
		t.Fatalf("stats %v: %v", jsonRows, err)
	}
}

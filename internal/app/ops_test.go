package app_test

import (
	"net/http"
	"strings"
	"testing"
)

func TestDeploymentsAndInsights(t *testing.T) {
	_, c := newApp(t)
	// a wrong deploy token is rejected
	req, _ := http.NewRequest("POST", c.srv.URL+"/api/deployments", strings.NewReader(`{"environment":"prod","sha":"abcdef1"}`))
	req.Header.Set("Authorization", "Bearer nope")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad deploy token: %d", resp.StatusCode)
	}
	// the dashboard session can record one
	c.do("POST", "/api/deployments", map[string]any{"environment": "prod", "sha": "abcdef1234"}, nil, 201)
	c.do("POST", "/api/deployments", map[string]any{"environment": "prod", "sha": "not-hex"}, nil, 400)
	var ds []map[string]any
	c.do("GET", "/api/deployments", nil, &ds, 200)
	if len(ds) != 1 || ds[0]["sha"] != "abcdef1234" {
		t.Fatalf("deployments: %v", ds)
	}
	var ins map[string]any
	c.do("GET", "/api/insights", nil, &ins, 200)
	if _, ok := ins["carry_stack"]; !ok {
		t.Fatalf("insights: %v", ins)
	}
}

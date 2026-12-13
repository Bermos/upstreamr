package config

import "testing"

func TestExampleConfigLoads(t *testing.T) {
	c, err := Load("../../upstreamr.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Repos) != 3 || c.Schedule == nil || c.Schedule.TimeZone != "Europe/Zurich" || len(c.Agents) != 1 {
		t.Fatalf("unexpected config: %+v", c)
	}
}

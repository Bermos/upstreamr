package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "c.yaml")
	os.WriteFile(p, []byte(`
public_url: https://upstreamr.example.com/
workspace: devlake
repos:
  - { name: apache/devlake, role: upstream }
  - { name: Bermos/devlake, role: fork, upstream: apache/devlake }
integration:
  - { repo: Bermos/devlake, branch: integration, base: upstream/main, environment: prod, build: merge }
schedule:
  time_zone: Europe/Zurich
  work_days: [1,2,3,4,5]
  work_start_hour: 8
  work_end_hour: 18
  work_interval_minutes: 15
  off_interval_minutes: 60
`), 0o600)
	t.Setenv("UPSTREAMR_GITHUB_CLIENT_SECRET", "s3cret")
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.PublicURL != "https://upstreamr.example.com" || c.GitHub.ClientSecret != "s3cret" || len(c.Repos) != 2 || c.Schedule.TimeZone != "Europe/Zurich" {
		t.Fatalf("%+v", c)
	}
}

func TestValidate(t *testing.T) {
	c := &Config{Database: "sqlite:x", Repos: []RepoConfig{{Name: "a/b", Role: "fork"}}}
	if err := c.Validate(); err == nil {
		t.Fatal("fork without upstream must fail")
	}
	c = &Config{Database: "postgres://x"}
	if err := c.Validate(); err == nil {
		t.Fatal("non-sqlite must fail for now")
	}
}

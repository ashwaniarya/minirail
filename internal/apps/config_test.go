package apps

import "testing"

func TestLoadConfigRejectsShortAdminPassword(t *testing.T) {
	env := map[string]string{"DOMAIN": "example.com", "WEBHOOK_SECRET": "sixteen-chars-ok", "ADMIN_PASSWORD": "eleven-char"}
	getenv := func(key string) string { return env[key] }
	if _, err := LoadConfig(getenv); err == nil {
		t.Fatal("11 character password accepted")
	}
	env["ADMIN_PASSWORD"] = "twelve-chars"
	env["WEBHOOK_SECRET"] = "fifteen-chars-x"
	if _, err := LoadConfig(getenv); err == nil {
		t.Fatal("15 character webhook secret accepted")
	}
	env["WEBHOOK_SECRET"] = "sixteen-chars-ok"
	config, err := LoadConfig(getenv)
	if err != nil {
		t.Fatal(err)
	}
	if config.Addr != "127.0.0.1:8080" {
		t.Errorf("default addr %q", config.Addr)
	}
}

package apps

import (
	"reflect"
	"testing"
)

func TestParseHosts(t *testing.T) {
	got := ParseHosts(" Angel.Example.com, smallshop.example.com\nangel.example.com ")
	want := []string{"angel.example.com", "smallshop.example.com"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if ParseHosts("") != nil {
		t.Fatal("empty input should give nil")
	}
}

func TestValidateHosts(t *testing.T) {
	base := App{Name: "x", Repo: "https://github.com/o/r", Branch: "main", Type: Web, Port: 8080, Root: ".", Replicas: 1}
	base.Hosts = []string{"angel.example.com"}
	if err := base.Validate(); err != nil {
		t.Fatalf("valid host rejected: %v", err)
	}
	for _, bad := range []string{"*.example.com", "nodots", "a b.example.com", "x.example.com/path", "UPPER.example.com"} {
		base.Hosts = []string{bad}
		if err := base.Validate(); err == nil {
			t.Errorf("host %q should be rejected", bad)
		}
	}
}

func TestCheckHostsFree(t *testing.T) {
	other := App{Name: "shop", Hosts: []string{"shop.example.org"}}
	mine := App{Name: "blog", Hosts: []string{"blog.example.org"}}
	if err := mine.CheckHostsFree("example.com", []App{other, mine}); err != nil {
		t.Fatalf("own host rejected: %v", err)
	}
	for _, bad := range []string{"console.example.com", "shop.example.org", "shop.example.com"} {
		mine.Hosts = []string{bad}
		if err := mine.CheckHostsFree("example.com", []App{other, mine}); err == nil {
			t.Errorf("host %q should be rejected", bad)
		}
	}
}

func TestCheckHostsFreeReservesApexWwwConsoleCaseInsensitively(t *testing.T) {
	for _, host := range []string{"example.com", "www.example.com", "console.example.com", "Console.Example.com"} {
		if err := (App{Name: "a", Hosts: []string{host}}).CheckHostsFree("example.com", nil); err == nil {
			t.Errorf("%s accepted", host)
		}
	}
	other := []App{{Name: "b", Hosts: []string{"shop.dev"}}}
	if err := (App{Name: "a", Hosts: []string{"SHOP.dev"}}).CheckHostsFree("example.com", other); err == nil {
		t.Error("case-variant duplicate accepted")
	}
}

func TestCheckHostsFreeRejectsCollisionsWithDefaultHostsInBothDirections(t *testing.T) {
	shop := App{Name: "shop", Hosts: []string{"blog.example.com"}}
	blog := App{Name: "blog"}
	if err := blog.CheckHostsFree("example.com", []App{shop, blog}); err == nil {
		t.Error("default host already claimed as another app's extra host was accepted")
	}
	other := App{Name: "blog"}
	taker := App{Name: "shop", Hosts: []string{"blog.example.com"}}
	if err := taker.CheckHostsFree("example.com", []App{other, taker}); err == nil {
		t.Error("extra host equal to another app's default host was accepted")
	}
}

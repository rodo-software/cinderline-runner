package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kardianos/service"
	"github.com/rodo-software/cinderline-runner/internal/name"
)

// CLR-539: the unit the library writes holds the whole PATH, quoted and
// with systemd's specifiers escaped.
func TestUnitHoldsTheWholePath(t *testing.T) {
	home, bin := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)

	i := slices.IndexFunc(service.AvailableSystems(), func(s service.System) bool { return s.String() == "linux-systemd" })
	if i < 0 {
		t.Fatal("the library has no linux-systemd")
	}
	path := `/home/u/My Tools/bin:/opt/100%h:/a"b\c:/usr/bin`
	s, err := service.AvailableSystems()[i].New(nopService{}, serviceConfig("linux", "/usr/bin/true", path))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Install(); err != nil {
		t.Fatal(err)
	}
	unit, err := os.ReadFile(filepath.Join(home, ".config/systemd/user", name.Name+".service"))
	if err != nil {
		t.Fatal(err)
	}
	want := `Environment="PATH=/home/u/My Tools/bin:/opt/100%%h:/a\"b\\c:/usr/bin"`
	if !slices.Contains(strings.Split(string(unit), "\n"), want) {
		t.Errorf("no line %s in the unit:\n%s", want, unit)
	}
}

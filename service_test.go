package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestServiceUnit(t *testing.T) {
	unit, err := renderServiceUnit("ops", "/home/ops/Orbit data")
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{"User=ops\n", "ExecStart=/usr/local/bin/orbitops -data \"/home/ops/Orbit data\"\n", "Restart=on-failure\n", "KillMode=mixed\n", "WantedBy=multi-user.target\n"} {
		if !strings.Contains(string(unit), setting) {
			t.Fatalf("missing %q: %s", setting, unit)
		}
	}
	for _, wrong := range []string{"Group=root", "User=root", "HOME=/root", ".sh", "/var/lib/orbitops", "\r"} {
		if strings.Contains(string(unit), wrong) {
			t.Fatalf("unexpected setting %s", wrong)
		}
	}
	for _, invalid := range []string{"relative", "/", "/tmp/x\nUser=root", "/tmp/x\" --help", "/tmp/$HOME", "/tmp/%u", "/tmp/x\\"} {
		if _, err := renderServiceUnit("ops", invalid); err == nil {
			t.Errorf("accepted %q", invalid)
		}
	}
	if _, err := renderServiceUnit("ops\nUser=root", "/home/ops"); err == nil {
		t.Fatal("accepted invalid account")
	}
	if err := installService([]string{"unexpected"}); err == nil || !strings.Contains(err.Error(), "[-remote]") {
		t.Fatal("expected usage for an unexpected positional argument")
	}
}

func TestServiceLocalInstall(t *testing.T) {
	root := t.TempDir()
	image := filepath.Join(root, "build")
	if err := os.WriteFile(image, []byte("version1"), 0600); err != nil {
		t.Fatal(err)
	}
	unit, err := renderServiceUnit("ops", "/home/ops/.orbitops")
	if err != nil {
		t.Fatal(err)
	}
	if err := installServiceFiles(root, image, unit, false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, serviceUnit)
	if installed, err := os.ReadFile(path); err != nil || !bytes.Equal(installed, unit) || bytes.Contains(installed, []byte("0.0.0.0")) {
		t.Fatal("unexpected local service unit", err)
	}
	if _, err := os.Stat(path + ".d"); !os.IsNotExist(err) {
		t.Fatal("local installation should not install a drop-in", err)
	}
}

func TestServiceInstallAndUpgrade(t *testing.T) {
	root := t.TempDir()
	image := filepath.Join(root, "build")
	installed := filepath.Join(root, serviceBinary)
	path := filepath.Join(root, serviceUnit)
	profile := filepath.Join(path+".d", "remote.conf")
	write := func(file, text string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(file string) string {
		t.Helper()
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	unit, err := renderServiceUnit("ops", "/home/ops/.orbitops")
	if err != nil {
		t.Fatal(err)
	}
	write(image, "version1")
	if err := installServiceFiles(root, image, unit, true); err != nil {
		t.Fatal(err)
	}
	conf := read(profile)
	if read(installed) != "version1" || !bytes.Equal([]byte(read(path)), unit) ||
		strings.TrimSpace(conf) != "[Service]\nEnvironment=ORBITOPS_ADDR=0.0.0.0:17650" {
		t.Fatal("missing binary, unit or remote settings")
	}
	if runtime.GOOS != "windows" {
		for file, mode := range map[string]os.FileMode{installed: 0755, path: 0644, profile: 0644} {
			if st, e := os.Stat(file); e != nil || st.Mode().Perm() != mode {
				t.Fatalf("incorrect permissions on %s", file)
			}
		}
	}
	if err := installServiceFiles(root, image, unit, true); err != nil {
		t.Fatal(err)
	}
	if err := installServiceFiles(root, image, nil, false); err != nil || read(profile) != conf {
		t.Fatal("plain upgrade changed the remote settings", err)
	}
	existing := "[Service]\nUser=root\nExecStart=/usr/local/bin/orbitops -data /var/lib/orbitops\n"
	custom := "[Service]\nEnvironment=ORBITOPS_ADDR=[::1]:17650\n"
	write(path, existing)
	write(profile, custom)
	write(image, "version2")
	if err := installServiceFiles(root, image, unit, false); err == nil {
		t.Fatal("overrode existing user")
	}
	if err := installServiceFiles(root, image, nil, true); err == nil {
		t.Fatal("overrode custom remote settings")
	}
	if read(installed) != "version1" {
		t.Fatal("changed binary after configuration conflict")
	}
	if err := installServiceFiles(root, image, nil, false); err != nil {
		t.Fatal(err)
	}
	if read(installed) != "version2" || read(profile) != custom || read(path) != existing {
		t.Fatal("upgrade did not preserve settings")
	}
}

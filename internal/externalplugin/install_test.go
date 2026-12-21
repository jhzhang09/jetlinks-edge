package externalplugin

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/jhzhang09/jetlinks-edge/internal/core"
)

func buildTestPluginBundleTarGz(t *testing.T, manifestName string, manifestData []byte, extraFiles map[string][]byte, wrapDir string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)

	add := func(name string, data []byte, mode int64) {
		if wrapDir != "" {
			name = wrapDir + "/" + name
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Size: int64(len(data)), Mode: mode, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	add(manifestName, manifestData, 0o644)
	for name, data := range extraFiles {
		add(name, data, 0o755)
	}
	_ = tw.Close()
	_ = gzw.Close()
	return buf.Bytes()
}

func buildTestPluginBundleZip(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range files {
		fw, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	_ = zw.Close()
	return buf.Bytes()
}

func TestInstallBundleAndRemovePlugin(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping subprocess plugin build test in -short mode")
	}

	buildDir := t.TempDir()
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	binName := "south-simulator" + ext
	binPath := filepath.Join(buildDir, binName)
	if out, err := exec.Command("go", "build", "-o", binPath, "github.com/jhzhang09/jetlinks-edge/cmd/plugins/south-simulator").CombinedOutput(); err != nil {
		t.Fatalf("build south-simulator: %v\n%s", err, out)
	}
	manifestBytes, err := exec.Command(binPath, "--print-manifest").Output()
	if err != nil {
		t.Fatalf("print manifest: %v", err)
	}
	binBytes, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatal(err)
	}

	pluginDir := t.TempDir()
	drivers := core.NewDriverRegistry()
	north := core.NewNorthRegistry()
	// Register a built-in driver to verify conflict protection.
	drivers.RegisterExtension(core.ExtensionDescriptor{Type: "modbus-tcp", Name: "Modbus TCP", Version: "1.0.0"}, func(context.Context, string, core.DriverConfig) (core.SouthDriver, error) {
		return nil, nil
	})
	mgr := NewManager(pluginDir, drivers, north)
	defer mgr.Close()

	// 1. Install valid wrapped .tar.gz bundle.
	tgz := buildTestPluginBundleTarGz(t, "south-simulator.json", manifestBytes, map[string][]byte{binName: binBytes}, "south-simulator-pkg")
	info, cs, err := mgr.InstallBundle(bytes.NewReader(tgz), "south-simulator.tar.gz", 64<<20)
	if err != nil {
		t.Fatalf("InstallBundle tar.gz failed: %v", err)
	}
	if info.Descriptor.Type != "simulator" || len(cs.DriverTypes) != 1 || cs.DriverTypes[0] != "simulator" {
		t.Fatalf("unexpected install result: info=%+v cs=%+v", info, cs)
	}

	// 2. Reject zip-slip traversal.
	badZip := buildTestPluginBundleZip(t, map[string][]byte{"../evil.sh": []byte("#!/bin/sh")})
	if _, _, err := mgr.InstallBundle(bytes.NewReader(badZip), "evil.zip", 64<<20); !errors.Is(err, ErrInvalidPluginBundle) {
		t.Fatalf("expected ErrInvalidPluginBundle for zip-slip, got %v", err)
	}

	// 3. Reject missing executable referenced by manifest.
	missingExe := buildTestPluginBundleTarGz(t, "south-simulator.json", manifestBytes, nil, "")
	if _, _, err := mgr.InstallBundle(bytes.NewReader(missingExe), "missing.tgz", 64<<20); !errors.Is(err, ErrInvalidPluginBundle) {
		t.Fatalf("expected ErrInvalidPluginBundle for missing executable, got %v", err)
	}

	// 4. Reject overriding built-in driver type.
	builtinManifest := []byte(`{"apiVersion":"jetlinks-edge-plugin/v2","kind":"driver","command":"./` + binName + `","descriptor":{"type":"modbus-tcp","name":"Fake","version":"1.0.0"}}`)
	conflictZip := buildTestPluginBundleZip(t, map[string][]byte{
		"conflict.json": builtinManifest,
		binName:         binBytes,
	})
	if _, _, err := mgr.InstallBundle(bytes.NewReader(conflictZip), "conflict.zip", 64<<20); !errors.Is(err, ErrBuiltinPluginConflict) {
		t.Fatalf("expected ErrBuiltinPluginConflict, got %v", err)
	}

	// 5. Remove installed plugin cleans manifest, binary, and registry entry.
	rmCS, err := mgr.RemovePlugin("south-simulator.json")
	if err != nil {
		t.Fatalf("RemovePlugin failed: %v", err)
	}
	if len(rmCS.RemovedDriverTypes) != 1 || rmCS.RemovedDriverTypes[0] != "simulator" {
		t.Fatalf("unexpected remove changeset: %+v", rmCS)
	}
	if drivers.Has("simulator") {
		t.Fatal("expected simulator unregistered after RemovePlugin")
	}
	if _, err := os.Stat(filepath.Join(pluginDir, "south-simulator.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected manifest removed, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(pluginDir, binName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected binary removed, err=%v", err)
	}
}

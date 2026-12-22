// Copyright © 2026 Harness Inc.
// SPDX-License-Identifier: Apache-2.0

package mgmt

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/harness/cli/v3/pkg/cmdctx"
	"github.com/harness/cli/v3/pkg/hbase"
	"github.com/harness/cli/v3/pkg/release"
)

func TestDockerCredentialHelperName(t *testing.T) {
	if got := dockerCredentialHelperName("linux"); got != "docker-credential-harness" {
		t.Fatalf("Unix helper name = %q", got)
	}
	if got := dockerCredentialHelperName("windows"); got != "docker-credential-harness.exe" {
		t.Fatalf("Windows helper name = %q", got)
	}
}

func TestInstallDockerCredentialHelperCreatesAndRefreshes(t *testing.T) {
	for _, goos := range []string{"linux", "windows"} {
		t.Run(goos, func(t *testing.T) {
			installDir := filepath.Join(t.TempDir(), "custom path with spaces")
			path := filepath.Join(installDir, dockerCredentialHelperName(goos))
			if err := os.MkdirAll(installDir, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("stale helper"), 0600); err != nil {
				t.Fatal(err)
			}
			want := "#!/bin/sh\nexec \"$(dirname \"$0\")/harness\" auth docker-helper \"$@\"\n"
			if goos == "windows" {
				want = "current harness.exe contents"
				if err := os.WriteFile(filepath.Join(installDir, "harness.exe"), []byte(want), 0755); err != nil {
					t.Fatal(err)
				}
			}
			if err := installDockerCredentialHelperForOS(installDir, goos); err != nil {
				t.Fatal(err)
			}
			contents, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(contents) != want {
				t.Fatalf("helper = %q, want refreshed content %q", contents, want)
			}
			if info, err := os.Stat(path); err != nil {
				t.Fatal(err)
			} else if info.Mode().Perm() != 0755 {
				t.Fatalf("helper mode = %04o, want 0755", info.Mode().Perm())
			}
			if _, err := os.Stat(filepath.Join(installDir, "docker-credential-harness.cmd")); !os.IsNotExist(err) {
				t.Fatalf("unexpected batch launcher or stat error: %v", err)
			}
			if goos == "windows" {
				want = "upgraded harness.exe contents"
				if err := os.WriteFile(filepath.Join(installDir, "harness.exe"), []byte(want), 0755); err != nil {
					t.Fatal(err)
				}
				if err := installDockerCredentialHelperForOS(installDir, goos); err != nil {
					t.Fatal(err)
				}
				contents, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if string(contents) != want {
					t.Fatalf("refreshed helper = %q, want upgraded binary %q", contents, want)
				}
			}
		})
	}
}

func TestInstallCLIHandlerDefaultPathCoreOnly(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home with spaces")
	if err := os.MkdirAll(home, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	installDir := filepath.Join(home, ".local", "bin")
	installFakeCLIRelease(t, "v2.0.0")
	setInstallTestVersion(t, "1.0.0")

	err := InstallCLIHandler(&cmdctx.Ctx{FlagValues: map[string]any{
		"version":   "v2.0.0",
		"force":     true,
		"core-only": true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	assertInstalledDockerHelper(t, installDir)
	if _, err := os.Stat(filepath.Join(installDir, installedBinaryName(installBinaryName))); err != nil {
		t.Fatalf("installed harness binary: %v", err)
	}
}

func TestInstallCLIHandlerPreservesDockerConfig(t *testing.T) {
	for _, defaultDir := range []bool{true, false} {
		t.Run(fmt.Sprintf("default=%t", defaultDir), func(t *testing.T) {
			home := filepath.Join(t.TempDir(), "home with spaces")
			t.Setenv("HOME", home)
			t.Setenv("LOCALAPPDATA", home)
			dockerDir := filepath.Join(home, ".docker")
			if err := os.MkdirAll(dockerDir, 0700); err != nil {
				t.Fatal(err)
			}
			configPath := filepath.Join(dockerDir, "config.json")
			original := []byte("{\n  \"auths\": {\"registry.example.test\": {\"auth\": \"already-present\"}},\n  \"experimental\": \"enabled\"\n}\n")
			if err := os.WriteFile(configPath, original, 0640); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(configPath, 0640); err != nil {
				t.Fatal(err)
			}

			installDir := filepath.Join(t.TempDir(), "custom install path with spaces")
			flags := map[string]any{
				"version":   "v2.0.0",
				"force":     true,
				"core-only": true,
			}
			if defaultDir {
				installDir = filepath.Join(home, ".local", "bin")
				if runtime.GOOS == "windows" {
					installDir = filepath.Join(home, "Programs", "harness")
				}
			} else {
				flags["install-dir"] = installDir
			}
			installFakeCLIRelease(t, "v2.0.0")
			setInstallTestVersion(t, "1.0.0")

			if err := InstallCLIHandler(&cmdctx.Ctx{FlagValues: flags}); err != nil {
				t.Fatal(err)
			}
			assertInstalledDockerHelper(t, installDir)
			if info, err := os.Stat(filepath.Join(installDir, installedBinaryName(installBinaryName))); err != nil || info.IsDir() {
				t.Fatalf("installed harness binary: info=%v err=%v", info, err)
			}
			contents, err := os.ReadFile(configPath)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(contents, original) {
				t.Fatalf("Docker config bytes changed:\n got: %q\nwant: %q", contents, original)
			}
			info, err := os.Stat(configPath)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0640 {
				t.Fatalf("Docker config mode = %04o, want 0640", info.Mode().Perm())
			}
		})
	}
}

func TestInstallCLIHandlerAlreadyCurrentCustomPath(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	installDir := filepath.Dir(executable)
	if err := os.WriteFile(filepath.Join(installDir, installedBinaryName(installBinaryName)), []byte("current harness binary"), 0755); err != nil {
		t.Fatal(err)
	}
	installFakeCLIRelease(t, "v2.0.0")
	setInstallTestVersion(t, "2.0.0")

	err = InstallCLIHandler(&cmdctx.Ctx{FlagValues: map[string]any{
		"version":     "v2.0.0",
		"install-dir": installDir,
		"core-only":   true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	assertInstalledDockerHelper(t, installDir)
}

func TestInstallCLIHandlerCurrentVersionInstallsMissingDestinationBinary(t *testing.T) {
	for _, coreOnly := range []bool{true, false} {
		for _, defaultDir := range []bool{true, false} {
			t.Run(fmt.Sprintf("core-only=%t/default=%t", coreOnly, defaultDir), func(t *testing.T) {
				home := filepath.Join(t.TempDir(), "home with spaces")
				t.Setenv("HOME", home)
				t.Setenv("LOCALAPPDATA", home)
				installDir := filepath.Join(t.TempDir(), "new install dir with spaces")
				flags := map[string]any{
					"version":     "v2.0.0",
					"install-dir": installDir,
					"core-only":   coreOnly,
				}
				if defaultDir {
					delete(flags, "install-dir")
					installDir = filepath.Join(home, ".local", "bin")
					if runtime.GOOS == "windows" {
						installDir = filepath.Join(home, "Programs", "harness")
					}
				}
				installFakeCLIRelease(t, "v2.0.0")
				setInstallTestVersion(t, "2.0.0")

				if err := InstallCLIHandler(&cmdctx.Ctx{FlagValues: flags}); err != nil {
					t.Fatal(err)
				}
				binaryPath := filepath.Join(installDir, installedBinaryName(installBinaryName))
				if info, err := os.Stat(binaryPath); err != nil || info.IsDir() {
					t.Fatalf("current-version install did not create harness binary: info=%v err=%v", info, err)
				}
				assertInstalledDockerHelper(t, installDir)
			})
		}
	}
}

func TestInstallCLIHandlerCheckDoesNotCreateHelper(t *testing.T) {
	installDir := filepath.Join(t.TempDir(), "read only check")
	installFakeCLIRelease(t, "v2.0.0")
	setInstallTestVersion(t, "1.0.0")

	err := InstallCLIHandler(&cmdctx.Ctx{FlagValues: map[string]any{
		"version":     "v2.0.0",
		"install-dir": installDir,
		"force":       true,
		"check":       true,
		"core-only":   true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	name := dockerCredentialHelperName(runtime.GOOS)
	if _, err := os.Stat(filepath.Join(installDir, name)); !os.IsNotExist(err) {
		t.Fatalf("--check created launcher or returned unexpected stat error: %v", err)
	}
	if _, err := os.Stat(installDir); !os.IsNotExist(err) {
		t.Fatalf("--check created install directory or returned unexpected stat error: %v", err)
	}
}

func assertInstalledDockerHelper(t *testing.T, installDir string) {
	t.Helper()
	name := dockerCredentialHelperName(runtime.GOOS)
	contents, err := os.ReadFile(filepath.Join(installDir, name))
	if err != nil {
		t.Fatal(err)
	}
	want := "#!/bin/sh\nexec \"$(dirname \"$0\")/harness\" auth docker-helper \"$@\"\n"
	if runtime.GOOS == "windows" {
		binary, err := os.ReadFile(filepath.Join(installDir, "harness.exe"))
		if err != nil {
			t.Fatal(err)
		}
		want = string(binary)
	}
	if string(contents) != want {
		t.Fatalf("helper = %q, want %q", contents, want)
	}
}

func setInstallTestVersion(t *testing.T, version string) {
	t.Helper()
	oldVersion, oldDistribution := hbase.Version, hbase.Distribution
	hbase.Version, hbase.Distribution = version, ""
	t.Cleanup(func() {
		hbase.Version, hbase.Distribution = oldVersion, oldDistribution
	})
}

type installRoundTripFunc func(*http.Request) (*http.Response, error)

func (f installRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func installFakeCLIRelease(t *testing.T, version string) {
	t.Helper()
	platform, err := detectPlatform()
	if err != nil {
		t.Fatal(err)
	}
	plainVersion := strings.TrimPrefix(version, "v")
	archiveName := fmt.Sprintf("harness-core_%s_%s%s", plainVersion, platform, archiveExtensionForPlatform(platform))
	archive := installTestArchive(t, archiveExtensionForPlatform(platform))
	checksum := fmt.Sprintf("%x", sha256.Sum256(archive))
	rel := release.Release{
		TagName: version,
		Assets: []release.Asset{
			{Name: archiveName, BrowserDownloadURL: "https://downloads.example/" + archiveName},
			{Name: "harness_" + plainVersion + "_checksums.txt", BrowserDownloadURL: "https://downloads.example/checksums.txt"},
		},
	}
	oldTransport := http.DefaultTransport
	http.DefaultTransport = installRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		var body []byte
		switch r.URL.String() {
		case "https://api.github.com/repos/harness/cli/releases/tags/" + version:
			body, err = json.Marshal(rel)
		case "https://downloads.example/" + archiveName:
			body = archive
		case "https://downloads.example/checksums.txt":
			body = []byte(checksum + "  " + archiveName + "\n")
		default:
			return nil, fmt.Errorf("unexpected install request: %s", r.URL)
		}
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = oldTransport })
}

func installTestArchive(t *testing.T, extension string) []byte {
	t.Helper()
	var buffer bytes.Buffer
	if extension == ".zip" {
		zipWriter := zip.NewWriter(&buffer)
		entry, err := zipWriter.Create(installedBinaryName(installBinaryName))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte("#!/bin/sh\nexit 0\n")); err != nil {
			t.Fatal(err)
		}
		if err := zipWriter.Close(); err != nil {
			t.Fatal(err)
		}
		return buffer.Bytes()
	}
	gzipWriter := gzip.NewWriter(&buffer)
	tarWriter := tar.NewWriter(gzipWriter)
	contents := []byte("#!/bin/sh\nexit 0\n")
	if err := tarWriter.WriteHeader(&tar.Header{Name: installedBinaryName(installBinaryName), Mode: 0755, Size: int64(len(contents))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tarWriter.Write(contents); err != nil {
		t.Fatal(err)
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

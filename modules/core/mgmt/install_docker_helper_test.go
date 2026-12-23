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
	"errors"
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
	t.Run("linux", func(t *testing.T) {
		installDir := filepath.Join(t.TempDir(), "custom path with spaces")
		path := filepath.Join(installDir, dockerCredentialHelperName("linux"))
		if err := os.MkdirAll(installDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("stale helper"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := installDockerCredentialHelperForOS(installDir, "linux"); err != nil {
			t.Fatal(err)
		}
		contents, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		want := "#!/bin/sh\nexec \"$(dirname \"$0\")/harness\" auth docker-helper \"$@\"\n"
		if string(contents) != want {
			t.Fatalf("helper = %q, want refreshed content %q", contents, want)
		}
		if info, err := os.Stat(path); err != nil {
			t.Fatal(err)
		} else if info.Mode().Perm() != 0755 {
			t.Fatalf("helper mode = %04o, want 0755", info.Mode().Perm())
		}
	})

	t.Run("windows", func(t *testing.T) {
		installDir := filepath.Join(t.TempDir(), "custom path with spaces")
		source := filepath.Join(installDir, "harness.exe")
		path := filepath.Join(installDir, dockerCredentialHelperName("windows"))
		if err := os.MkdirAll(installDir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(source, []byte("current harness.exe contents"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("stale independent helper"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+".new", []byte("stale staging artifact"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := installDockerCredentialHelperForOS(installDir, "windows"); err != nil {
			t.Fatal(err)
		}
		oldSourceInfo := assertSameFile(t, source, path)
		assertFileContents(t, path, "current harness.exe contents")

		staging := source + ".new"
		if err := os.WriteFile(staging, []byte("upgraded harness.exe contents"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(staging, source); err != nil {
			t.Fatal(err)
		}
		assertFileContents(t, path, "current harness.exe contents")
		if err := installDockerCredentialHelperForOS(installDir, "windows"); err != nil {
			t.Fatal(err)
		}
		newSourceInfo := assertSameFile(t, source, path)
		assertFileContents(t, path, "upgraded harness.exe contents")
		helperInfo, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if os.SameFile(oldSourceInfo, helperInfo) || os.SameFile(oldSourceInfo, newSourceInfo) {
			t.Fatal("refreshed helper still references the replaced harness.exe inode")
		}
		if _, err := os.Stat(filepath.Join(installDir, "docker-credential-harness.cmd")); !os.IsNotExist(err) {
			t.Fatalf("unexpected batch launcher or stat error: %v", err)
		}
		if _, err := os.Stat(path + ".new"); !os.IsNotExist(err) {
			t.Fatalf("unexpected copied staging binary or stat error: %v", err)
		}
	})
}

func TestInstallDockerCredentialHelperHardLinkFailureDoesNotCopy(t *testing.T) {
	for _, targetExists := range []bool{false, true} {
		t.Run(fmt.Sprintf("target exists=%t", targetExists), func(t *testing.T) {
			installDir := filepath.Join(t.TempDir(), "unsupported hard links with spaces")
			source := filepath.Join(installDir, "harness.exe")
			path := filepath.Join(installDir, dockerCredentialHelperName("windows"))
			staging := path + ".new"
			if err := os.MkdirAll(installDir, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(source, []byte("one physical harness binary"), 0755); err != nil {
				t.Fatal(err)
			}
			if targetExists {
				if err := os.WriteFile(path, []byte("previous working helper"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			linkErr := errors.New("synthetic hard-link unsupported failure")
			oldLinkFile := linkFileFn
			linkFileFn = func(oldname, newname string) error {
				if oldname != source || newname != staging {
					t.Fatalf("hard-link paths = %q, %q; want %q, %q", oldname, newname, source, staging)
				}
				if err := os.WriteFile(newname, []byte("partial staging artifact"), 0755); err != nil {
					t.Fatal(err)
				}
				return linkErr
			}
			t.Cleanup(func() { linkFileFn = oldLinkFile })

			err := installDockerCredentialHelperForOS(installDir, "windows")
			if !errors.Is(err, linkErr) || !strings.Contains(err.Error(), "hard link") || !strings.Contains(err.Error(), "filesystem with hard-link support") {
				t.Fatalf("install error = %v, want clear hard-link failure", err)
			}
			if targetExists {
				assertFileContents(t, path, "previous working helper")
			} else if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
				t.Fatalf("failed hard link created a helper: %v", statErr)
			}
			if _, statErr := os.Stat(staging); !os.IsNotExist(statErr) {
				t.Fatalf("failed hard link left a staging artifact: %v", statErr)
			}
			assertFileContents(t, source, "one physical harness binary")
			if _, statErr := os.Stat(filepath.Join(installDir, "docker-credential-harness.cmd")); !os.IsNotExist(statErr) {
				t.Fatalf("failed hard link created a batch fallback: %v", statErr)
			}
		})
	}
}

func TestInstallDockerCredentialHelperRenameFailurePreservesHelper(t *testing.T) {
	for _, targetExists := range []bool{false, true} {
		t.Run(fmt.Sprintf("target exists=%t", targetExists), func(t *testing.T) {
			installDir := filepath.Join(t.TempDir(), "rename failure with spaces")
			source := filepath.Join(installDir, "harness.exe")
			path := filepath.Join(installDir, dockerCredentialHelperName("windows"))
			staging := path + ".new"
			if err := os.MkdirAll(installDir, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(source, []byte("one physical harness binary"), 0755); err != nil {
				t.Fatal(err)
			}
			if targetExists {
				if err := os.WriteFile(path, []byte("previous working helper"), 0755); err != nil {
					t.Fatal(err)
				}
			}
			renameErr := errors.New("synthetic helper rename failure")
			oldRenameFile := renameFileFn
			renameFileFn = func(oldname, newname string) error {
				if oldname != staging || newname != path {
					t.Fatalf("rename paths = %q, %q; want %q, %q", oldname, newname, staging, path)
				}
				return renameErr
			}
			t.Cleanup(func() { renameFileFn = oldRenameFile })

			err := installDockerCredentialHelperForOS(installDir, "windows")
			if !errors.Is(err, renameErr) || !strings.Contains(err.Error(), "replacing Docker credential helper hard link") {
				t.Fatalf("install error = %v, want replacement failure", err)
			}
			if targetExists {
				assertFileContents(t, path, "previous working helper")
			} else if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
				t.Fatalf("failed replacement created a helper: %v", statErr)
			}
			if _, statErr := os.Stat(staging); !os.IsNotExist(statErr) {
				t.Fatalf("failed replacement left a staging artifact: %v", statErr)
			}
			assertFileContents(t, source, "one physical harness binary")
			if _, statErr := os.Stat(filepath.Join(installDir, "docker-credential-harness.cmd")); !os.IsNotExist(statErr) {
				t.Fatalf("failed replacement created a batch fallback: %v", statErr)
			}
		})
	}
}

func TestInstallDockerCredentialHelperStagingFailurePreservesHelper(t *testing.T) {
	for _, targetExists := range []bool{false, true} {
		t.Run(fmt.Sprintf("target exists=%t", targetExists), func(t *testing.T) {
			installDir := filepath.Join(t.TempDir(), "staging failure with spaces")
			source := filepath.Join(installDir, "harness.exe")
			path := filepath.Join(installDir, dockerCredentialHelperName("windows"))
			staging := path + ".new"
			if err := os.MkdirAll(filepath.Join(staging, "occupied"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(source, []byte("one physical harness binary"), 0755); err != nil {
				t.Fatal(err)
			}
			if targetExists {
				if err := os.WriteFile(path, []byte("previous working helper"), 0755); err != nil {
					t.Fatal(err)
				}
			}

			err := installDockerCredentialHelperForOS(installDir, "windows")
			if err == nil || !strings.Contains(err.Error(), "removing stale staged Docker credential helper hard link") {
				t.Fatalf("install error = %v, want staging cleanup failure", err)
			}
			if targetExists {
				assertFileContents(t, path, "previous working helper")
			} else if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
				t.Fatalf("failed staging cleanup created a helper: %v", statErr)
			}
			assertFileContents(t, source, "one physical harness binary")
		})
	}
}

func TestMaybeRefreshDockerCredentialHelper(t *testing.T) {
	previousExecutable, previousInstall := executableFn, installDockerCredentialHelperFn
	t.Cleanup(func() { executableFn, installDockerCredentialHelperFn = previousExecutable, previousInstall })
	installDir := t.TempDir()
	harness := filepath.Join(installDir, installedBinaryName(installBinaryName))

	for _, tc := range []struct {
		name, exe string
		args      []string
		want      bool
	}{
		{name: "post install", exe: harness, args: []string{"harness", hbase.PostInstallFlag}, want: true},
		{name: "post upgrade", exe: harness, args: []string{"harness", hbase.PostUpgradeFlag}, want: true},
		{name: "ordinary command", exe: harness, args: []string{"harness", "version"}},
		{name: "no arguments", exe: harness, args: []string{"harness"}},
		{name: "renamed binary", exe: filepath.Join(installDir, "other"), args: []string{"other", hbase.PostUpgradeFlag}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var installedInto string
			executableFn = func() (string, error) { return tc.exe, nil }
			installDockerCredentialHelperFn = func(dir string) error {
				installedInto = dir
				return nil
			}
			MaybeRefreshDockerCredentialHelper(tc.args)
			want := ""
			if tc.want {
				want = installDir
			}
			if installedInto != want {
				t.Fatalf("installed into %q, want %q", installedInto, want)
			}
		})
	}
}

func TestInstallDockerCredentialHelperReplacesSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks needs elevated rights on Windows")
	}
	installDir := t.TempDir()
	harness := filepath.Join(installDir, "harness")
	if err := os.WriteFile(harness, []byte("harness binary"), 0755); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(installDir, dockerCredentialHelperName("linux"))
	if err := os.Symlink("harness", helper); err != nil {
		t.Fatal(err)
	}
	if err := installDockerCredentialHelperForOS(installDir, "linux"); err != nil {
		t.Fatal(err)
	}
	assertFileContents(t, harness, "harness binary")
	if info, err := os.Lstat(helper); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("helper is still a link: %v, %v", info, err)
	}
}

func assertSameFile(t *testing.T, source, helper string) os.FileInfo {
	t.Helper()
	sourceInfo, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	helperInfo, err := os.Stat(helper)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(sourceInfo, helperInfo) {
		t.Fatalf("%s and %s are independent physical files", source, helper)
	}
	return sourceInfo
}

func assertFileContents(t *testing.T, path, want string) {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != want {
		t.Fatalf("%s contents = %q, want %q", path, contents, want)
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
	path := filepath.Join(installDir, name)
	if runtime.GOOS == "windows" {
		assertSameFile(t, filepath.Join(installDir, "harness.exe"), path)
		return
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "#!/bin/sh\nexec \"$(dirname \"$0\")/harness\" auth docker-helper \"$@\"\n"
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

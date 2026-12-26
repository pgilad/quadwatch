package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

func TestRunUpdatePreservesContinuedEnvironment(t *testing.T) {
	repository, closeRegistry := testRegistry(t)
	defer closeRegistry()
	writeRandomImage(t, repository, "1.3.0")
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "app.container")
	template := "[Container]\r\nImage= \\\r\n  %s:%s\r\nEnvironment=LABEL=some \\\r\n# keep\r\n  Image=%s:9.0.0"
	original := fmt.Sprintf(template, repository, "1.2.0", repository)
	if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runUpdate([]string{"--break-on-error", path}); err != nil {
		t.Fatal(err)
	}
	assertFileContents(t, path, fmt.Sprintf(template, repository, "1.3.0", repository))
}

func TestRunUpdateChecksGitHubReleaseTags(t *testing.T) {
	repository, closeRegistry := testRegistry(t)
	defer closeRegistry()
	writeRandomImage(t, repository, "1.3.0")

	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	gh := filepath.Join(dir, "gh")
	if err := os.WriteFile(gh, []byte("#!/bin/sh\nprintf '%s\\n' \"$TEST_RELEASE_TAG\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "quadwatch.yaml")
	configData := fmt.Sprintf("repositories:\n  %s:\n    github_release: owner/repo\n    include_prereleases: true\n", repository)
	if err := os.WriteFile(config, []byte(configData), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		tag     string
		wantErr string
	}{
		{tag: "v1.3.0+build.1", wantErr: "invalid registry tag"},
		{tag: "v1.4.0", wantErr: "MANIFEST_UNKNOWN"},
		{tag: "v1.3.0"},
	} {
		t.Run(tt.tag, func(t *testing.T) {
			t.Setenv("TEST_RELEASE_TAG", tt.tag)
			path := filepath.Join(t.TempDir(), "app.container")
			original := fmt.Sprintf("[Container]\nImage=%s:1.2.0\n", repository)
			if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
				t.Fatal(err)
			}
			err := runUpdate([]string{"--break-on-error", "--config", config, path})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("runUpdate() error = %v, want %q", err, tt.wantErr)
				}
				assertFileContents(t, path, original)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			assertFileContents(t, path, fmt.Sprintf("[Container]\nImage=%s:1.3.0\n", repository))
		})
	}
}

func TestRunUpdatePinChangesTagAndTopLevelDigest(t *testing.T) {
	repository, closeRegistry := testRegistry(t)
	defer closeRegistry()
	oldIndex := writeRandomIndex(t, repository, "1.2.0")
	newIndex := writeRandomIndex(t, repository, "1.3.0")
	oldDigest, err := oldIndex.Digest()
	if err != nil {
		t.Fatal(err)
	}
	newDigest, err := newIndex.Digest()
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	path := filepath.Join(dir, "app.container")
	original := fmt.Sprintf("# keep\n[cOnTaInEr]\n  iMaGe = \"docker://%s:1.2.0@%s\" ; keep\n\n[Unit]\nDescription=Keep me\n", repository, oldDigest)
	if err := os.WriteFile(path, []byte(original), 0o640); err != nil {
		t.Fatal(err)
	}

	output := captureStdout(t, func() {
		if err := runUpdate([]string{"--pin", dir}); err != nil {
			t.Fatal(err)
		}
	})
	want := fmt.Sprintf("# keep\n[cOnTaInEr]\n  iMaGe = \"docker://%s:1.3.0@%s\" ; keep\n\n[Unit]\nDescription=Keep me\n", repository, newDigest)
	assertFileContents(t, path, want)
	if !strings.Contains(output, "Updated 1 image in 1 file:") || !strings.Contains(output, path+":") || !strings.Contains(output, "tag     1.2.0 → 1.3.0") || !strings.Contains(output, "digest  sha256:") {
		t.Fatalf("runUpdate() output = %q", output)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("updated mode = %o, want 640", info.Mode().Perm())
	}
}

func TestRunUpdatePinVersionFormatChange(t *testing.T) {
	repository, closeRegistry := testRegistry(t)
	defer closeRegistry()
	oldIndex := writeRandomIndex(t, repository, "10.11.11")
	newIndex := writeRandomIndex(t, repository, "12.4")
	oldDigest, err := oldIndex.Digest()
	if err != nil {
		t.Fatal(err)
	}
	newDigest, err := newIndex.Digest()
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	path := filepath.Join(dir, "jellyfin.container")
	original := fmt.Sprintf("[Container]\nImage=%s:10.11.11@%s\n", repository, oldDigest)
	if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := runUpdate([]string{"--pin", "--dry-run", dir}); err != nil {
		t.Fatal(err)
	}
	assertFileContents(t, path, original)
	if err := runUpdate([]string{"--pin", dir}); err != nil {
		t.Fatal(err)
	}
	assertFileContents(t, path, fmt.Sprintf("[Container]\nImage=%s:12.4@%s\n", repository, newDigest))
}

func TestRunUpdatePinSameMajorPerQuadlet(t *testing.T) {
	repository, closeRegistry := testRegistry(t)
	defer closeRegistry()
	pinnedUnit := func(tag string) string {
		t.Helper()
		digest, err := writeRandomIndex(t, repository, tag).Digest()
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("[Container]\nImage=%s:%s@%s\n", repository, tag, digest)
	}
	original := pinnedUnit("18.7-trixie")
	sureUpdate := pinnedUnit("18.9-trixie")
	paperlessUpdate := pinnedUnit("19.1-trixie")
	writeRandomImage(t, repository, "18.8-trixie")
	writeRandomImage(t, repository, "18.10-alpine")

	dir := t.TempDir()
	surePath := filepath.Join(dir, "sure", "sure-db.container")
	paperlessPath := filepath.Join(dir, "paperless-ngx", "paperless-db.container")
	for _, path := range []string{surePath, paperlessPath} {
		if err := os.Mkdir(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	configPath := filepath.Join(dir, "quadwatch.yaml")
	if err := os.WriteFile(configPath, []byte("quadlets:\n  sure-db.container:\n    same_major: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	args := []string{"--pin", "--break-on-error", "--config", configPath, dir}
	for range 2 {
		if err := runUpdate(args); err != nil {
			t.Fatal(err)
		}
		assertFileContents(t, surePath, sureUpdate)
		assertFileContents(t, paperlessPath, paperlessUpdate)
	}
}

func TestRunUpdateDoesNotUseFetchDigestConfiguration(t *testing.T) {
	repository, closeRegistry := testRegistry(t)
	defer closeRegistry()
	writeRandomImage(t, repository, "1.2.0")
	writeRandomImage(t, repository, "1.3.0")

	dir := t.TempDir()
	path := filepath.Join(dir, "app.container")
	if err := os.WriteFile(path, []byte(fmt.Sprintf("[Container]\nImage=%s:1.2.0\n", repository)), 0o644); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "quadwatch.yaml")
	if err := os.WriteFile(configPath, []byte("fetch:\n  check_digest_pinned: true\n  resolve_digests: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := runUpdate([]string{"--config", configPath, dir}); err != nil {
		t.Fatal(err)
	}
	assertFileContents(t, path, fmt.Sprintf("[Container]\nImage=%s:1.3.0\n", repository))
}

func TestRunUpdateAlwaysPinConfigChangesTagAndDigest(t *testing.T) {
	repository, closeRegistry := testRegistry(t)
	defer closeRegistry()
	oldIndex := writeRandomIndex(t, repository, "1.2.0")
	newIndex := writeRandomIndex(t, repository, "1.3.0")
	oldDigest, err := oldIndex.Digest()
	if err != nil {
		t.Fatal(err)
	}
	newDigest, err := newIndex.Digest()
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "app.container")
	if err := os.WriteFile(path, []byte(fmt.Sprintf("[Container]\nImage=%s:1.2.0@%s\n", repository, oldDigest)), 0o644); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "quadwatch.yaml")
	if err := os.WriteFile(configPath, []byte("always_pin: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := runUpdate([]string{"--config", configPath, dir}); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("[Container]\nImage=%s:1.3.0@%s\n", repository, newDigest)
	assertFileContents(t, path, want)
}

func TestRunUpdateSkipsPinnedImageWithoutPinFlag(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir := t.TempDir()
	path := filepath.Join(dir, "app.container")
	original := "[Container]\nImage=example.invalid/app:1.2.0@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n"
	if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runUpdate([]string{dir}); err != nil {
		t.Fatal(err)
	}
	assertFileContents(t, path, original)
}

func TestRunPinSkipsExistingPins(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.container")
	original := "[Container]\nImage=example.invalid/app:1.2.0@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n\n[Image]\nImage=example.invalid/sidecar@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb\n"
	if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runPin([]string{dir}); err != nil {
		t.Fatal(err)
	}
	assertFileContents(t, path, original)
}

func TestRunPinMakesLatestExplicitAndUsesTopLevelDigest(t *testing.T) {
	repository, closeRegistry := testRegistry(t)
	defer closeRegistry()
	index := writeRandomIndex(t, repository, "latest")
	digest, err := index.Digest()
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "app.container")
	if err := os.WriteFile(path, []byte(fmt.Sprintf("[Container]\nImage=docker://%s # keep\n", repository)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runPin([]string{dir}); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("[Container]\nImage=docker://%s:latest@%s # keep\n", repository, digest)
	assertFileContents(t, path, want)
}

func TestRunPinDryRunDoesNotWrite(t *testing.T) {
	repository, closeRegistry := testRegistry(t)
	defer closeRegistry()
	writeRandomImage(t, repository, "1.2.0")

	dir := t.TempDir()
	path := filepath.Join(dir, "app.container")
	original := fmt.Sprintf("[Container]\nImage=%s:1.2.0\n", repository)
	if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	output := captureStdout(t, func() {
		if err := runPin([]string{"--dry-run", dir}); err != nil {
			t.Fatal(err)
		}
	})
	assertFileContents(t, path, original)
	if !strings.Contains(output, "Would pin 1 image in 1 file:") || !strings.Contains(output, path+":") || !strings.Contains(output, "digest  unpinned → sha256:") {
		t.Fatalf("runPin() dry-run output = %q", output)
	}
}

func TestRunPinLookupFailureChangesNoFiles(t *testing.T) {
	repository, closeRegistry := testRegistry(t)
	defer closeRegistry()
	writeRandomImage(t, repository, "1.2.0")
	failingRegistry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer failingRegistry.Close()
	failingRepository := strings.TrimPrefix(failingRegistry.URL, "http://") + "/example/missing"

	dir := t.TempDir()
	path := filepath.Join(dir, "app.container")
	original := fmt.Sprintf("[Container]\nImage=%s:1.2.0\n\n[Image]\nImage=%s:1.2.0\n", repository, failingRepository)
	if err := os.WriteFile(path, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	err := runPin([]string{"--break-on-error", dir})
	if err == nil || !strings.Contains(err.Error(), "image lookup(s) failed") {
		t.Fatalf("runPin() error = %v", err)
	}
	assertFileContents(t, path, original)
}

func TestWriteCommandsRejectUnsafeImageSources(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	for _, command := range []struct {
		name string
		run  func([]string) error
		args []string
	}{
		{name: "update", run: runUpdate},
		{name: "update and pin", run: runUpdate, args: []string{"--pin"}},
		{name: "pin", run: runPin},
	} {
		t.Run(command.name, func(t *testing.T) {
			repo, closeRegistry := testRegistry(t)
			defer closeRegistry()
			current := writeRandomImage(t, repo, "1.2.0")
			newer := writeRandomImage(t, repo, "1.3.0")

			dir := t.TempDir()
			shortUnit := filepath.Join(dir, "short.container")
			overriddenUnit := filepath.Join(dir, "override.container")
			safeUnit := filepath.Join(dir, "safe.container")
			linkedUnit := filepath.Join(dir, "linked.container")
			brokenUnit := filepath.Join(dir, "broken.container")
			linkTarget := filepath.Join(t.TempDir(), "target.container")
			dropIn := filepath.Join(dir, "override.container.d", "10-image.conf")
			if err := os.Mkdir(filepath.Dir(dropIn), 0o755); err != nil {
				t.Fatal(err)
			}
			shortImage := "[Container]\nImage=docker://example/short:1.2.0\n"
			qualifiedImage := fmt.Sprintf("[Container]\nImage=%s:1.2.0\n", repo)
			override := fmt.Sprintf("[Container]\nImage=%s:1.3.0\n", repo)
			for path, data := range map[string]string{shortUnit: shortImage, overriddenUnit: qualifiedImage, safeUnit: qualifiedImage, linkTarget: qualifiedImage, dropIn: override} {
				if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Symlink(linkTarget, linkedUnit); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("missing.container", brokenUnit); err != nil {
				t.Fatal(err)
			}

			args := append([]string{"--break-on-error"}, command.args...)
			err := command.run(append(args, dir))
			if err == nil || !strings.Contains(err.Error(), "short image name") || !strings.Contains(err.Error(), "Image= override") {
				t.Fatalf("strict write command error = %v", err)
			}
			for _, path := range []string{linkedUnit, brokenUnit} {
				if !strings.Contains(err.Error(), path+" is a symbolic link") {
					t.Errorf("missing symbolic link error for %s in %v", path, err)
				}
			}
			assertFileContents(t, safeUnit, qualifiedImage)

			stderr := captureStderr(t, func() {
				if err := command.run(append(command.args, dir)); err != nil {
					t.Fatal(err)
				}
			})
			for _, path := range []string{shortUnit, overriddenUnit, dropIn, linkedUnit, brokenUnit} {
				if !strings.Contains(stderr, path) {
					t.Fatalf("missing warning for %s in %q", path, stderr)
				}
			}
			assertFileContents(t, shortUnit, shortImage)
			assertFileContents(t, overriddenUnit, qualifiedImage)
			assertFileContents(t, dropIn, override)
			assertFileContents(t, linkTarget, qualifiedImage)
			if got, err := os.Readlink(linkedUnit); err != nil || got != linkTarget {
				t.Errorf("readlink %s = %q, %v, want %q", linkedUnit, got, err, linkTarget)
			}
			reference := repo + ":1.3.0"
			if command.name != "update" {
				selected := newer
				if command.name == "pin" {
					reference = repo + ":1.2.0"
					selected = current
				}
				digest, err := selected.Digest()
				if err != nil {
					t.Fatal(err)
				}
				reference += "@" + digest.String()
			}
			assertFileContents(t, safeUnit, "[Container]\nImage="+reference+"\n")
		})
	}
}

func testRegistry(t *testing.T) (string, func()) {
	t.Helper()
	server := httptest.NewServer(registry.New())
	repository := strings.TrimPrefix(server.URL, "http://") + "/example/app"
	return repository, server.Close
}

func writeRandomImage(t *testing.T, repository, tag string) v1.Image {
	t.Helper()
	image, err := random.Image(256, 1)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := name.NewTag(repository+":"+tag, name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(ref, image); err != nil {
		t.Fatal(err)
	}
	return image
}

func writeRandomIndex(t *testing.T, repository, tag string) v1.ImageIndex {
	t.Helper()
	index, err := random.Index(256, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := name.NewTag(repository+":"+tag, name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteIndex(ref, index); err != nil {
		t.Fatal(err)
	}
	return index
}

func assertFileContents(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("file contents = %q, want %q", got, want)
	}
}

package main

import (
	"context"
	"encoding/csv"
	"flag"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

func TestNewestCompatible(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		current string
		tags    []string
		want    string
		wantErr bool
	}{
		{
			name:    "semver",
			current: "1.2.3",
			tags:    []string{"1.2.2", "1.2.3", "1.3.0", "2.0.0-alpine"},
			want:    "1.3.0",
		},
		{
			name:    "v prefix",
			current: "v2.7.0",
			tags:    []string{"2.8.0", "v2.7.1", "v2.8.0-alpine"},
			want:    "v2.7.1",
		},
		{
			name:    "prefixed release keeps segment count",
			current: "release-4.0.16.2944",
			tags:    []string{"release-9831336", "release-4.0.17.2952", "nightly-4.0.18.1"},
			want:    "release-4.0.17.2952",
		},
		{
			name:    "suffix must match",
			current: "1.2.3-alpine",
			tags:    []string{"1.2.4", "1.2.4-alpine", "1.3.0-bookworm"},
			want:    "1.2.4-alpine",
		},
		{
			name:    "numeric image revision may change",
			current: "5.1.4-2",
			tags:    []string{"5.1.4-3", "5.2.3", "5.2.3-alpine", "5.2.3-1"},
			want:    "5.2.3-1",
		},
		{
			name:    "numeric image revision orders equal versions",
			current: "5.2.3-1",
			tags:    []string{"5.2.3-1", "5.2.3-2"},
			want:    "5.2.3-2",
		},
		{
			name:    "normalized equal version is not newer",
			current: "8.32.0",
			tags:    []string{"8.31.0", "8.32", "8.32.0"},
			want:    "",
		},
		{
			name:    "less precise floating tag is not newer",
			current: "9.0.4-alpine",
			tags:    []string{"9.1-alpine", "9.0.5-alpine"},
			want:    "9.0.5-alpine",
		},
		{
			name:    "non version tag",
			current: "latest",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := newestCompatible(tt.current, tt.tags)
			if (err != nil) != tt.wantErr {
				t.Fatalf("newestCompatible() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr && err != errUnsupportedTagShape {
				t.Fatalf("newestCompatible() error = %v, want unsupported tag shape", err)
			}
			if got != tt.want {
				t.Fatalf("newestCompatible() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNewestCompatiblePrereleasesRequireOptIn(t *testing.T) {
	t.Parallel()

	current := "v0.7.2-alpha.10"
	tags := []string{"v0.7.2-alpha.9", "v0.7.2-alpha.11"}

	got, err := newestCompatible(current, tags)
	if err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatalf("newestCompatible() = %q, want no prerelease update without opt-in", got)
	}

	got, err = newestCompatibleWithOptions(current, tags, compatibilityOptions{includePrereleases: true})
	if err != nil {
		t.Fatal(err)
	}
	if got != "v0.7.2-alpha.11" {
		t.Fatalf("newestCompatibleWithOptions() = %q, want v0.7.2-alpha.11", got)
	}
}

func TestNewestCompatiblePrereleaseOptInAllowsStableRelease(t *testing.T) {
	t.Parallel()

	got, err := newestCompatibleWithOptions("v0.7.2-alpha.10", []string{"v0.7.2-alpha.11", "v0.7.2"}, compatibilityOptions{includePrereleases: true})
	if err != nil {
		t.Fatal(err)
	}
	if got != "v0.7.2" {
		t.Fatalf("newestCompatibleWithOptions() = %q, want v0.7.2", got)
	}
}

func TestScanImagesReturnsParseErrors(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	badQuadlet := filepath.Join(dir, "bad.container")
	if err := os.WriteFile(badQuadlet, []byte("[Container\nImage=postgres:16\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := scanImages(dir)
	if err == nil {
		t.Fatal("scanImages() succeeded with malformed quadlet")
	}
	if got := err.Error(); !strings.Contains(got, "parse quadlet") || !strings.Contains(got, badQuadlet) {
		t.Fatalf("scanImages() error = %q, want parse error with path", got)
	}
}

func TestUnsupportedTagShapeIsSkippedWithoutGitHubLookup(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	var fetcher updateFetcher
	update := fetcher.fetchOneGitHubRelease(t.Context(), Image{
		File:       "app.container",
		Image:      "example/app:latest",
		Repository: "example/app",
		Tag:        "latest",
	}, "owner/repo")
	if update.Error != "" {
		t.Fatalf("fetchOneGitHubRelease() error = %q", update.Error)
	}
	if update.SkipReason != "unsupported tag shape" {
		t.Fatalf("fetchOneGitHubRelease() skip reason = %q", update.SkipReason)
	}
	if update.Update {
		t.Fatal("fetchOneGitHubRelease() marked skipped image as update")
	}
	if got := updateStatus(update); got != "skipped" {
		t.Fatalf("updateStatus() = %q, want skipped", got)
	}
	if len(fetcher.githubReleaseCache) != 0 {
		t.Fatal("fetchOneGitHubRelease() looked up GitHub release for unsupported tag")
	}
}

func TestFetchOneRegistrySkipsUnsupportedTagBeforeRepositoryParsing(t *testing.T) {
	t.Parallel()

	update := fetchOneRegistry(t.Context(), Image{
		File:       "app.container",
		Image:      "not a valid repo:latest",
		Repository: "not a valid repo",
		Tag:        "latest",
	})
	if update.Error != "" {
		t.Fatalf("fetchOneRegistry() error = %q", update.Error)
	}
	if update.SkipReason != "unsupported tag shape" {
		t.Fatalf("fetchOneRegistry() skip reason = %q", update.SkipReason)
	}
	if update.Update {
		t.Fatal("fetchOneRegistry() marked skipped image as update")
	}
}

func TestDigestPinnedImageIsSkippedBeforeRepositoryParsing(t *testing.T) {
	t.Parallel()

	update := fetchOneRegistry(t.Context(), Image{
		File:       "app.container",
		Image:      "not a valid repo:1.2.3@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Repository: "not a valid repo",
		Tag:        "1.2.3",
		Digest:     "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	if update.Error != "" {
		t.Fatalf("fetchOneRegistry() error = %q", update.Error)
	}
	if update.SkipReason != "digest-pinned image" {
		t.Fatalf("fetchOneRegistry() skip reason = %q", update.SkipReason)
	}
	if update.Update {
		t.Fatal("fetchOneRegistry() marked digest-pinned image as update")
	}
}

func TestDigestPinnedImageCanBeCheckedAndResolved(t *testing.T) {
	t.Parallel()

	repository := "ghcr.io/example/app"
	newestTag := "1.3.0"
	newestDigest := "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	fetcher := &updateFetcher{
		options: FetchConfig{CheckDigestPinned: true, ResolveDigests: true},
		registryTagCache: map[string]registryTagResult{
			repository: {tags: []string{newestTag}},
		},
		registryDigestCache: map[string]registryDigestResult{
			repository + "\x00" + newestTag: {digest: newestDigest},
		},
	}
	update := fetcher.fetchOneRegistry(t.Context(), Image{
		File:       "app.container",
		Image:      repository + ":1.2.3@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Repository: repository,
		Tag:        "1.2.3",
		Digest:     "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	if update.Error != "" || update.SkipReason != "" {
		t.Fatalf("fetchOneRegistry() = %#v, want successful update", update)
	}
	if !update.Update || update.NewestTag != newestTag || update.NewestDigest != newestDigest {
		t.Fatalf("fetchOneRegistry() = %#v", update)
	}
}

func TestFetchRegistryDigestReturnsTopLevelIndexDigest(t *testing.T) {
	t.Parallel()

	registryServer := httptest.NewServer(registry.New())
	t.Cleanup(registryServer.Close)
	repository := strings.TrimPrefix(registryServer.URL, "http://") + "/example/app"
	ref, err := name.NewTag(repository+":2.0.0", name.Insecure)
	if err != nil {
		t.Fatal(err)
	}
	index, err := random.Index(256, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	want, err := index.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.WriteIndex(ref, index); err != nil {
		t.Fatal(err)
	}

	got, err := fetchRegistryDigest(t.Context(), repository, "2.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if got != want.String() {
		t.Fatalf("fetchRegistryDigest() = %q, want %q", got, want)
	}
}

func TestNormalizeImage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		raw        string
		wantOK     bool
		wantImage  string
		wantRepo   string
		wantTag    string
		wantDigest string
	}{
		{
			name:      "docker hub library default registry",
			raw:       "postgres:16",
			wantOK:    true,
			wantImage: "postgres:16",
			wantRepo:  "index.docker.io/library/postgres",
			wantTag:   "16",
		},
		{
			name:      "untagged image defaults to latest",
			raw:       "ghcr.io/owner/app",
			wantOK:    true,
			wantImage: "ghcr.io/owner/app",
			wantRepo:  "ghcr.io/owner/app",
			wantTag:   "latest",
		},
		{
			name:      "docker transport is stripped before parsing",
			raw:       "docker://ghcr.io/owner/app:v1.2.3",
			wantOK:    true,
			wantImage: "ghcr.io/owner/app:v1.2.3",
			wantRepo:  "ghcr.io/owner/app",
			wantTag:   "v1.2.3",
		},
		{
			name:       "digest pinned image with tag",
			raw:        "ghcr.io/owner/app:1.2.3@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			wantOK:     true,
			wantImage:  "ghcr.io/owner/app:1.2.3@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			wantRepo:   "ghcr.io/owner/app",
			wantTag:    "1.2.3",
			wantDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		},
		{
			name:       "digest pinned image without tag",
			raw:        "ghcr.io/owner/app@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			wantOK:     true,
			wantImage:  "ghcr.io/owner/app@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			wantRepo:   "ghcr.io/owner/app",
			wantTag:    "",
			wantDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		},
		{
			name:   "ignored local transport",
			raw:    "oci:local",
			wantOK: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			img, ok := normalizeImage("app.container", tt.raw)
			if ok != tt.wantOK {
				t.Fatalf("normalizeImage() ok = %v, want %v", ok, tt.wantOK)
			}
			if !tt.wantOK {
				return
			}
			if img.Image != tt.wantImage || img.Repository != tt.wantRepo || img.Tag != tt.wantTag || img.Digest != tt.wantDigest {
				t.Fatalf("normalizeImage() = %#v", img)
			}
		})
	}
}

func TestParseQuadletExtractsSupportedSectionsAndSkipsLocalTransports(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "app.container")
	data := []byte(`
[Container]
Image=docker://ghcr.io/example/app:v1.2.3

[Image]
Image=quay.io/example/sidecar:2.0

[Volume]
Image=oci:local-volume
`)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}

	images, err := parseQuadlet(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 2 {
		t.Fatalf("parseQuadlet() found %d images, want 2: %#v", len(images), images)
	}
	assertImage := func(index int, repo, tag string) {
		t.Helper()
		if images[index].File != path || images[index].Repository != repo || images[index].Tag != tag {
			t.Fatalf("image[%d] = %#v", index, images[index])
		}
	}
	assertImage(0, "ghcr.io/example/app", "v1.2.3")
	assertImage(1, "quay.io/example/sidecar", "2.0")
}

func TestScanImagesRecursesAndIgnoresUnsupportedFiles(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	nested := filepath.Join(root, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "ignored.service"), []byte("[Container]\nImage=postgres:16\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "app.image"), []byte("[Image]\nImage=ghcr.io/example/app:1.0.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	images, err := scanImages(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 1 {
		t.Fatalf("scanImages() found %d images, want 1: %#v", len(images), images)
	}
	if images[0].Repository != "ghcr.io/example/app" || images[0].Tag != "1.0.0" {
		t.Fatalf("scanImages() = %#v", images[0])
	}
}

func TestScanImageFilesDetectsDropInOverrides(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name     string
		unit     string
		dropIn   string
		contents string
		fileOnly bool
		wantSkip bool
	}{
		{"unit", "app.container", "app.container.d", "[Container]\nImage=quay.io/example/app:2.0\n", true, true},
		{"type", "nested/app.container", "container.d", "[Container]\nImage=quay.io/example/app:2.0\n", false, true},
		{"prefix", "web-app.container", "web-.container.d", "[Container]\nImage=\n", false, true},
		{"template", "web-app@blue.container", "web-app@.container.d", "[Container]\nImage=app.image\n", false, true},
		{"implicit instance", "web-app@.container", "web-app@blue.container.d", "[Container]\nImage=app.image\n", false, true},
		{"template prefix", "web-app@blue.container", "web-@.container.d", "[Container]\nImage=app.image\n", false, true},
		{"unrelated directive", "app.container", "app.container.d", "[Container]\nEnvironment=Image=quay.io/example/app:2.0\n", false, false},
		{"unrelated unit", "app.container", "other.container.d", "[Container]\nImage=quay.io/example/app:2.0\n", false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			path := filepath.Join(root, tt.unit)
			dropIn := filepath.Join(root, tt.dropIn, "10-image.conf")
			for file, contents := range map[string]string{
				path:   "[Container]\nImage=quay.io/example/app:1.0\n",
				dropIn: tt.contents,
			} {
				if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(contents), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tt.fileOnly {
				root = path
			}
			scan, err := scanImageFiles(root, true)
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantSkip {
				if len(scan.Images) != 0 || len(scan.Skips) != 1 || !strings.Contains(scan.Skips[0], dropIn) {
					t.Fatalf("expected an override warning for %s, got images %#v and warnings %v", dropIn, scan.Images, scan.Skips)
				}
			} else if len(scan.Images) != 1 || len(scan.Skips) != 0 {
				t.Fatalf("expected the base image, got images %#v and warnings %v", scan.Images, scan.Skips)
			}
		})
	}
}

func TestFetchOneGitHubReleaseUsesLatestReleaseTagCompatibility(t *testing.T) {
	tests := []struct {
		name       string
		current    string
		releaseTag string
		want       string
	}{
		{name: "matching v prefix", current: "v1.2.0", releaseTag: "v1.3.0", want: "v1.3.0"},
		{name: "release adds v prefix", current: "1.2.0", releaseTag: "v1.3.0", want: "1.3.0"},
		{name: "release omits v prefix", current: "v1.2.0", releaseTag: "1.3.0", want: "v1.3.0"},
		{name: "release changes version format", current: "10.11.11", releaseTag: "v12.4", want: "12.4"},
		{name: "unrelated prefix remains incompatible", current: "release-1.2.0", releaseTag: "v1.3.0"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			binDir := t.TempDir()
			ghPath := filepath.Join(binDir, "gh")
			if err := os.WriteFile(ghPath, []byte("#!/bin/sh\nprintf '%s\\n' '"+tt.releaseTag+"'\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

			var fetcher updateFetcher
			update := fetcher.fetchOneGitHubRelease(t.Context(), Image{
				File:       "app.container",
				Image:      "ghcr.io/example/app:" + tt.current,
				Repository: "ghcr.io/example/app",
				Tag:        tt.current,
			}, "owner/repo")
			if update.Error != "" {
				t.Fatalf("fetchOneGitHubRelease() error = %q", update.Error)
			}
			if update.NewestTag != tt.want || update.Update != (tt.want != "") {
				t.Fatalf("fetchOneGitHubRelease() = %#v, want newest tag %q", update, tt.want)
			}
		})
	}
}

func TestFetchOneGitHubReleaseIncludesPrereleasesFromConfig(t *testing.T) {
	binDir := t.TempDir()
	argsPath := filepath.Join(binDir, "gh.args")
	t.Setenv("GH_ARGS", argsPath)
	ghPath := filepath.Join(binDir, "gh")
	if err := os.WriteFile(ghPath, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$GH_ARGS\"\nprintf '%s\\n' 'v0.7.2-alpha.11'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	var fetcher updateFetcher
	update := fetcher.fetchOneGitHubReleaseWithConfig(t.Context(), Image{
		File:       "app.container",
		Image:      "ghcr.io/we-promise/sure:0.7.2-alpha.10",
		Repository: "ghcr.io/we-promise/sure",
		Tag:        "0.7.2-alpha.10",
	}, RepositoryConfig{GitHubRelease: "we-promise/sure", IncludePrereleases: true})
	if update.Error != "" {
		t.Fatalf("fetchOneGitHubReleaseWithConfig() error = %q", update.Error)
	}
	if !update.Update || update.NewestTag != "0.7.2-alpha.11" {
		t.Fatalf("fetchOneGitHubReleaseWithConfig() = %#v", update)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(args), "release list") || strings.Contains(string(args), "--exclude-pre-releases") {
		t.Fatalf("gh args = %q, want release list including prereleases", string(args))
	}
}

func TestFetchOneGitHubReleaseSameMajor(t *testing.T) {
	binDir := t.TempDir()
	ghPath := filepath.Join(binDir, "gh")
	script := `#!/bin/sh
case "$*" in
	"release view "*) printf '%s\n' v19.1 ;;
	"release list "*--exclude-pre-releases) printf '%s\n' v19.1 v18.9 v18.8 ;;
	*) exit 1 ;;
esac
`
	if err := os.WriteFile(ghPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfg := Config{
		Repositories: map[string]RepositoryConfig{"ghcr.io/example/app": {GitHubRelease: "owner/repo"}},
		Quadlets:     map[string]QuadletConfig{"restricted.container": {SameMajor: true}},
	}
	images := []Image{
		{File: "restricted.container", Repository: "ghcr.io/example/app", Tag: "18.7"},
		{File: "default.container", Repository: "ghcr.io/example/app", Tag: "18.7"},
	}
	updates := fetchUpdates(t.Context(), images, cfg, false, colors{})
	for i, want := range []string{"18.9", "19.1"} {
		if update := updates[i]; update.Error != "" || !update.Update || update.NewestTag != want {
			t.Errorf("update for %s = %#v, want %s", images[i].File, update, want)
		}
	}
}

func TestFetchUpdatesRunsIndependentGitHubLookupsConcurrently(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TEST_GH_DIR", dir)
	// Each repository lookup waits for the other to start.
	script := `#!/bin/sh
case "$4" in
    owner/one) current=one; other=two ;;
    owner/two) current=two; other=one ;;
    *) exit 1 ;;
esac
printf '%s\n' "$current" >> "$TEST_GH_DIR/calls"
: > "$TEST_GH_DIR/$current"
while [ ! -f "$TEST_GH_DIR/$other" ]; do sleep 0.01; done
printf '%s\n' v1.1.0
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := Config{GitHubReleases: map[string]string{
		"ghcr.io/owner/one": "owner/one",
		"ghcr.io/owner/two": "owner/two",
	}}
	images := []Image{
		{File: "one.container", Repository: "ghcr.io/owner/one", Tag: "1.0.0"},
		{File: "one-worker.container", Repository: "ghcr.io/owner/one", Tag: "1.0.0"},
		{File: "two.container", Repository: "ghcr.io/owner/two", Tag: "1.0.0"},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, update := range fetchUpdates(ctx, images, cfg, false, colors{}) {
		if update.Error != "" || !update.Update || update.NewestTag != "1.1.0" {
			t.Errorf("update for %s = %#v, want 1.1.0", update.File, update)
		}
	}
	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil {
		t.Fatal(err)
	}
	if got := string(calls); got != "one\ntwo\n" && got != "two\none\n" {
		t.Errorf("gh calls = %q, want one call per repository", got)
	}
}

func TestFetchOneRegistryIncludesPrereleasesFromConfig(t *testing.T) {
	img := Image{
		File:       "app.container",
		Image:      "ghcr.io/we-promise/sure:v0.7.2-alpha.10",
		Repository: "ghcr.io/we-promise/sure",
		Tag:        "v0.7.2-alpha.10",
	}

	fetcher := &updateFetcher{registryTagCache: map[string]registryTagResult{
		"ghcr.io/we-promise/sure": {tags: []string{"v0.7.2-alpha.11"}},
	}}
	update := fetcher.fetchOneRegistry(t.Context(), img)
	if update.Error != "" {
		t.Fatalf("fetchOneRegistry() error = %q", update.Error)
	}
	if update.Update {
		t.Fatalf("fetchOneRegistry() = %#v, want no prerelease update without opt-in", update)
	}

	update = fetcher.fetchOneRegistryWithConfig(t.Context(), img, RepositoryConfig{IncludePrereleases: true})
	if update.Error != "" {
		t.Fatalf("fetchOneRegistryWithConfig() error = %q", update.Error)
	}
	if !update.Update || update.NewestTag != "v0.7.2-alpha.11" {
		t.Fatalf("fetchOneRegistryWithConfig() = %#v", update)
	}
}

func TestLoadConfigDefaultLookupOrder(t *testing.T) {
	tmp := t.TempDir()
	cwd := filepath.Join(tmp, "cwd")
	xdg := filepath.Join(tmp, "xdg")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(xdg, "quadwatch"), 0o755); err != nil {
		t.Fatal(err)
	}

	oldwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(oldwd) })
	if err := os.Chdir(cwd); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", xdg)

	xdgConfig := filepath.Join(xdg, "quadwatch", "config.yaml")
	if err := os.WriteFile(xdgConfig, []byte("fetch:\n  check_digest_pinned: true\n  resolve_digests: true\ngithub_releases:\n  ghcr.io/example/xdg: owner/xdg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.GitHubReleases["ghcr.io/example/xdg"]; got != "owner/xdg" {
		t.Fatalf("loadConfig() XDG entry = %q", got)
	}
	if !cfg.Fetch.CheckDigestPinned || !cfg.Fetch.ResolveDigests {
		t.Fatalf("loadConfig() XDG fetch config = %#v", cfg.Fetch)
	}

	cwdConfig := filepath.Join(cwd, cwdConfigPath)
	if err := os.WriteFile(cwdConfig, []byte("github_releases:\n  ghcr.io/example/cwd: owner/cwd\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err = loadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.GitHubReleases["ghcr.io/example/cwd"]; got != "owner/cwd" {
		t.Fatalf("loadConfig() cwd entry = %q", got)
	}
	if _, ok := cfg.GitHubReleases["ghcr.io/example/xdg"]; ok {
		t.Fatal("loadConfig() did not prefer cwd config over XDG config")
	}
}

func TestRepositoryConfigMergesLegacyGitHubRelease(t *testing.T) {
	t.Parallel()

	cfg := Config{
		GitHubReleases: map[string]string{"ghcr.io/we-promise/sure": "we-promise/sure"},
		Repositories: map[string]RepositoryConfig{
			"ghcr.io/we-promise/sure": {IncludePrereleases: true},
		},
	}
	repoConfig := cfg.repositoryConfig("ghcr.io/we-promise/sure")
	if repoConfig.GitHubRelease != "we-promise/sure" || !repoConfig.IncludePrereleases {
		t.Fatalf("repositoryConfig() = %#v", repoConfig)
	}
}

func TestLoadConfigRepositoryOptions(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "quadwatch.yaml")
	data := []byte(`repositories:
  ghcr.io/we-promise/sure:
    github_release: we-promise/sure
    include_prereleases: true
`)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	repoConfig := cfg.repositoryConfig("ghcr.io/we-promise/sure")
	if repoConfig.GitHubRelease != "we-promise/sure" || !repoConfig.IncludePrereleases {
		t.Fatalf("loadConfig() repository config = %#v", repoConfig)
	}
}

func TestLoadConfigFetchOptions(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "quadwatch.yaml")
	data := []byte(`fetch:
  check_digest_pinned: true
  resolve_digests: true
`)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Fetch.CheckDigestPinned || !cfg.Fetch.ResolveDigests {
		t.Fatalf("loadConfig() fetch config = %#v", cfg.Fetch)
	}
}

func TestLoadConfigAlwaysPin(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "quadwatch.yaml")
	if err := os.WriteFile(path, []byte("always_pin: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.AlwaysPin {
		t.Fatal("loadConfig() did not enable always_pin")
	}
}

func TestUpdatesWithAvailableUpdatesOrErrors(t *testing.T) {
	t.Parallel()

	updates := updatesWithAvailableUpdatesOrErrors([]Update{
		{Repository: "example/ok", CurrentTag: "1.0.0", NewestTag: "", Update: false},
		{Repository: "example/update", CurrentTag: "1.0.0", NewestTag: "1.1.0", Update: true},
		{Repository: "example/skipped", CurrentTag: "latest", SkipReason: "unsupported tag shape"},
		{Repository: "example/error", CurrentTag: "1.0.0", Error: "lookup failed"},
	})
	if len(updates) != 2 {
		t.Fatalf("updatesWithAvailableUpdatesOrErrors() length = %d, want 2: %#v", len(updates), updates)
	}
	if updates[0].Repository != "example/update" || updates[1].Repository != "example/error" {
		t.Fatalf("updatesWithAvailableUpdatesOrErrors() = %#v", updates)
	}
}

func TestUpdateErrorCount(t *testing.T) {
	t.Parallel()

	got := updateErrorCount([]Update{{Error: "one"}, {SkipReason: "skip"}, {Error: "two"}})
	if got != 2 {
		t.Fatalf("updateErrorCount() = %d, want 2", got)
	}
}

func TestCSVOutputReportsFlushErrors(t *testing.T) {
	readOnly, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = readOnly.Close() }()
	stdout := os.Stdout
	os.Stdout = readOnly
	defer func() { os.Stdout = stdout }()

	if err := outputImages(nil, "csv", colors{}); err == nil {
		t.Error("outputImages() succeeded with read-only stdout")
	}
	if err := outputUpdates(nil, "csv", colors{}, false); err == nil {
		t.Error("outputUpdates() succeeded with read-only stdout")
	}
}

func TestOutputUpdatesCSVIncludesSkipReason(t *testing.T) {
	output := captureStdout(t, func() {
		if err := outputUpdates([]Update{
			{
				File:       "app.container",
				Repository: "example/app",
				CurrentTag: "latest",
				SkipReason: "unsupported tag shape",
			},
		}, "csv", colors{}, false); err != nil {
			t.Fatal(err)
		}
	})

	records, err := csv.NewReader(strings.NewReader(output)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	wantHeader := []string{"quadlet", "image_name", "current_tag", "newest_tag", "update", "skip_reason", "error"}
	if strings.Join(records[0], ",") != strings.Join(wantHeader, ",") {
		t.Fatalf("CSV header = %#v, want %#v", records[0], wantHeader)
	}
	if got := records[1][5]; got != "unsupported tag shape" {
		t.Fatalf("CSV skip_reason = %q", got)
	}
}

func TestOutputUpdatesCSVIncludesResolvedDigestWhenEnabled(t *testing.T) {
	output := captureStdout(t, func() {
		if err := outputUpdates([]Update{
			{
				File:         "app.container",
				Repository:   "example/app",
				CurrentTag:   "1.0.0",
				NewestTag:    "1.1.0",
				NewestDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
				Update:       true,
			},
		}, "csv", colors{}, true); err != nil {
			t.Fatal(err)
		}
	})

	records, err := csv.NewReader(strings.NewReader(output)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if got := records[0][4]; got != "newest_digest" {
		t.Fatalf("CSV digest header = %q", got)
	}
	if got := records[1][4]; got != "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" {
		t.Fatalf("CSV newest_digest = %q", got)
	}
}

func TestOutputUpdatesTableIncludesStatusAndDetails(t *testing.T) {
	output := captureStdout(t, func() {
		if err := outputUpdates([]Update{
			{
				File:       "app.container",
				Repository: "example/app",
				CurrentTag: "latest",
				SkipReason: "unsupported tag shape",
			},
		}, "table", colors{}, false); err != nil {
			t.Fatal(err)
		}
	})

	if !strings.Contains(output, "STATUS") || !strings.Contains(output, "DETAILS") {
		t.Fatalf("table output missing status/details columns:\n%s", output)
	}
	if !strings.Contains(output, "skipped") || !strings.Contains(output, "unsupported tag shape") {
		t.Fatalf("table output missing skipped details:\n%s", output)
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	return captureOutput(t, &os.Stdout, fn)
}

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	return captureOutput(t, &os.Stderr, fn)
}

func captureOutput(t *testing.T, stream **os.File, fn func()) string {
	t.Helper()

	oldStream := *stream
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	*stream = w
	defer func() { *stream = oldStream }()

	fn()

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestPathArg(t *testing.T) {
	t.Parallel()

	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	if err := fs.Parse([]string{"/tmp/quadlets"}); err != nil {
		t.Fatal(err)
	}
	got, err := pathArg(fs)
	if err != nil {
		t.Fatal(err)
	}
	if got != "/tmp/quadlets" {
		t.Fatalf("pathArg() = %q", got)
	}

	fs = flag.NewFlagSet("test", flag.ContinueOnError)
	if err := fs.Parse([]string{"one", "two"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pathArg(fs); err == nil {
		t.Fatal("pathArg() succeeded with too many arguments")
	}
}

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
)

type scannedFile struct {
	Contents []byte
	Info     fs.FileInfo
}

type imageScan struct {
	Images []Image
	Files  map[string]scannedFile
	Skips  []string
}

var (
	quadletImageSections = []string{"container", "image", "volume"}
	quadletExtensions    = map[string]struct{}{
		".container": {},
		".image":     {},
		".volume":    {},
	}
	ignoredTransports = []string{"dir:", "docker-archive:", "oci-archive:", "oci:", "containers-storage:", "sif:"}
)

func scanImages(root string) ([]Image, error) {
	scan, err := scanImageFiles(root, true)
	if err != nil {
		return nil, err
	}
	return scan.Images, reportScanSkips(scan.Skips, false)
}

func reportScanSkips(skips []string, fail bool) error {
	if fail && len(skips) != 0 {
		return fmt.Errorf("cannot edit all images\n%s", strings.Join(skips, "\n"))
	}
	for _, skip := range skips {
		if _, err := fmt.Fprintf(os.Stderr, "warning: %s. Skipping this source.\n", skip); err != nil {
			return err
		}
	}
	return nil
}

func scanImageFiles(root string, followUnitSymlinks bool) (imageScan, error) {
	scan := imageScan{Files: map[string]scannedFile{}}
	var units []string
	dropInDirs := make(map[string][]string)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if isDropInDirectory(d) {
			dropInDirs[d.Name()] = append(dropInDirs[d.Name()], path)
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() || !isQuadletFile(d.Name()) {
			return nil
		}
		units = append(units, path)
		if path == root {
			// A single-file scan still needs the neighboring drop-in directories.
			dir := filepath.Dir(path)
			entries, err := os.ReadDir(dir)
			if err != nil {
				return fmt.Errorf("read drop-in directory entries in %s: %w", dir, err)
			}
			for _, entry := range entries {
				if isDropInDirectory(entry) {
					dropInDirs[entry.Name()] = append(dropInDirs[entry.Name()], filepath.Join(dir, entry.Name()))
				}
			}
		}
		return nil
	})
	if err != nil {
		return scan, err
	}

	overrides := make(map[string]string)
	for _, path := range units {
		info, err := os.Lstat(path)
		if err != nil {
			return scan, fmt.Errorf("stat quadlet %s: %w", path, err)
		}
		isSymlink := info.Mode()&fs.ModeSymlink != 0
		switch {
		case isSymlink && !followUnitSymlinks:
			scan.Skips = append(scan.Skips, fmt.Sprintf("%s is a symbolic link", path))
			continue
		case !info.Mode().IsRegular() && !isSymlink:
			scan.Skips = append(scan.Skips, fmt.Sprintf("%s is not a regular Quadlet file", path))
			continue
		}

		dropIn, err := findImageDropIn(filepath.Base(path), dropInDirs, overrides)
		if err != nil {
			return scan, err
		}
		if dropIn != "" {
			scan.Skips = append(scan.Skips, fmt.Sprintf("%s has an Image= override in %s", path, dropIn))
			continue
		}

		data, err := os.ReadFile(path)
		if err != nil {
			return scan, fmt.Errorf("read quadlet %s: %w", path, err)
		}
		found, err := parseQuadletData(path, data)
		if err != nil {
			return scan, fmt.Errorf("parse quadlet %s: %w", path, err)
		}
		scan.Images = append(scan.Images, found...)
		scan.Files[path] = scannedFile{Contents: data, Info: info}
	}
	return scan, nil
}

func isDropInDirectory(entry fs.DirEntry) bool {
	if !entry.IsDir() && entry.Type()&fs.ModeSymlink == 0 {
		return false
	}
	base, found := strings.CutSuffix(entry.Name(), ".d")
	return found && (isQuadletFile(base) || isQuadletFile("."+base))
}

func findImageDropIn(unit string, dirs map[string][]string, overrides map[string]string) (string, error) {
	names := quadletDropInNames(unit)
	ext := filepath.Ext(unit)
	stem := strings.TrimSuffix(unit, ext)
	if strings.HasSuffix(stem, "@") {
		// A drop-in can create an instance without a separate Quadlet file.
		for _, name := range slices.Sorted(maps.Keys(dirs)) {
			if name != unit+".d" && strings.HasPrefix(name, stem) && strings.HasSuffix(name, ext+".d") {
				names = append(names, name)
			}
		}
	}
	for _, name := range names {
		for _, dir := range dirs[name] {
			override, checked := overrides[dir]
			if !checked {
				var err error
				override, err = readImageDropIn(dir)
				if err != nil {
					return "", err
				}
				overrides[dir] = override
			}
			if override != "" {
				return override, nil
			}
		}
	}
	return "", nil
}

func quadletDropInNames(unit string) []string {
	ext := filepath.Ext(unit)
	names := []string{unit + ".d"}
	stem, instance, template := strings.Cut(strings.TrimSuffix(unit, ext), "@")
	if instance != "" {
		names = append(names, stem+"@"+ext+".d")
	}
	for end := strings.LastIndexByte(stem, '-'); end >= 0; end = strings.LastIndexByte(stem[:end], '-') {
		prefix := stem[:end+1]
		names = append(names, prefix+ext+".d")
		if template {
			names = append(names, prefix+"@"+ext+".d")
		}
	}
	return append(names, strings.TrimPrefix(ext, ".")+".d")
}

func readImageDropIn(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read drop-in directory %s: %w", dir, err)
	}
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) != ".conf" || entry.IsDir() {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := os.Stat(path)
		if err != nil {
			return "", fmt.Errorf("stat drop-in %s: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read drop-in %s: %w", path, err)
		}
		values, err := findImageValues(data)
		if err != nil {
			return "", fmt.Errorf("parse drop-in %s: %w", path, err)
		}
		for _, section := range quadletImageSections {
			if _, found := values[section]; found {
				return path, nil
			}
		}
	}
	return "", nil
}

func isQuadletFile(path string) bool {
	_, ok := quadletExtensions[filepath.Ext(path)]
	return ok
}

func parseQuadlet(path string) ([]Image, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseQuadletData(path, data)
}

func parseQuadletData(path string, data []byte) ([]Image, error) {
	values, err := findImageValues(data)
	if err != nil {
		return nil, err
	}
	var out []Image
	for _, section := range quadletImageSections {
		value := values[section]
		if section != "image" && (strings.HasSuffix(value.reference, ".image") || strings.HasSuffix(value.reference, ".build")) {
			continue
		}
		if img, ok := normalizeImage(path, value.reference); ok {
			img.Source = value.source
			out = append(out, img)
		}
	}
	return out, nil
}

type quadletImageValue struct {
	reference string
	source    ImageSource
}

type quadletLinePart struct {
	start  int
	offset int
	length int
}

func findImageValues(data []byte) (map[string]quadletImageValue, error) {
	values := make(map[string]quadletImageValue)
	section := ""
	var joined []byte
	var parts []quadletLinePart
	var quote []byte
	for offset, lineNumber := 0, 1; offset < len(data); lineNumber++ {
		physical, rest, _ := bytes.Cut(data[offset:], []byte{'\n'})
		lineStart := offset
		offset = len(data) - len(rest)
		if lineStart == 0 && bytes.HasPrefix(physical, []byte("\ufeff")) {
			physical = physical[3:]
			lineStart += 3
		}
		line := bytes.TrimSpace(physical)
		if len(quote) != 0 {
			if bytes.Contains(line, quote) {
				quote = nil
			}
			continue
		}
		if len(line) == 0 || line[0] == '#' || line[0] == ';' {
			continue
		}

		physicalOffset := lineStart + bytes.Index(physical, line)
		continued := line[len(line)-1] == '\\'
		if continued {
			line = line[:len(line)-1]
			continued = len(rest) != 0
		}
		if continued || len(parts) != 0 {
			parts = append(parts, quadletLinePart{start: len(joined), offset: physicalOffset, length: len(line)})
			joined = append(joined, line...)
			if continued {
				continue
			}
			line = joined
		} else {
			parts = append(parts, quadletLinePart{offset: physicalOffset, length: len(line)})
		}

		if len(line) == 0 {
			continue
		}
		if line[0] == '[' {
			closeIndex := bytes.LastIndexByte(line, ']')
			if closeIndex < 0 {
				return nil, fmt.Errorf("unterminated section on line %d", lineNumber)
			}
			section = strings.ToLower(strings.TrimSpace(string(line[1:closeIndex])))
		} else {
			delimiter := bytes.IndexAny(line, "=:")
			if delimiter < 0 {
				return nil, fmt.Errorf("invalid directive on line %d", lineNumber)
			}
			value := bytes.TrimSpace(line[delimiter+1:])
			for _, marker := range [][]byte{[]byte(`"""`), {'`'}} {
				if bytes.HasPrefix(value, marker) && !bytes.Contains(value[len(marker):], marker) {
					quote = marker
					break
				}
			}
			if strings.EqualFold(strings.TrimSpace(string(line[:delimiter])), "Image") {
				var image quadletImageValue
				if len(quote) == 0 {
					start, end := imageValueRange(line, delimiter+1)
					reference := bytes.TrimSpace(line[start:end])
					start += bytes.Index(line[start:end], reference)
					end = start + len(reference)
					image.reference = string(reference)
					// An edit must fit in one physical line to preserve the continuation.
					for _, part := range parts {
						if start >= part.start && end <= part.start+part.length {
							sourceStart := part.offset + start - part.start
							image.source = ImageSource{Start: sourceStart, End: sourceStart + end - start, Original: image.reference}
							break
						}
					}
				}
				values[section] = image
			}
		}
		joined = joined[:0]
		parts = parts[:0]
	}
	if len(quote) != 0 {
		return nil, fmt.Errorf("unterminated multiline value")
	}
	return values, nil
}

func imageValueRange(line []byte, valueOffset int) (int, int) {
	value := bytes.TrimSpace(line[valueOffset:])
	if len(value) == 0 {
		return valueOffset, valueOffset
	}
	start := valueOffset + bytes.Index(line[valueOffset:], value)

	if value[0] == '`' {
		if closeIndex := bytes.LastIndexByte(value[1:], '`'); closeIndex >= 0 {
			return start + 1, start + 1 + closeIndex
		}
	}
	if len(value) >= 6 && bytes.HasPrefix(value, []byte(`"""`)) {
		if closeIndex := bytes.LastIndex(value[3:], []byte(`"""`)); closeIndex >= 0 {
			return start + 3, start + 3 + closeIndex
		}
	}

	if commentIndex := bytes.IndexAny(value, "#;"); commentIndex >= 0 {
		value = bytes.TrimSpace(value[:commentIndex])
	}
	end := start + len(value)
	if len(value) >= 2 && (value[0] == '\'' || value[0] == '"') && value[len(value)-1] == value[0] && bytes.IndexByte(value[1:len(value)-1], value[0]) < 0 {
		return start + 1, end - 1
	}
	return start, end
}

func normalizeImage(file, raw string) (Image, bool) {
	if raw == "" {
		return Image{}, false
	}
	for _, prefix := range ignoredTransports {
		if strings.HasPrefix(raw, prefix) {
			return Image{}, false
		}
	}
	raw = strings.TrimPrefix(raw, "docker://")
	raw = strings.TrimPrefix(raw, "docker-daemon:")
	ref, err := name.ParseReference(raw, name.WithDefaultRegistry("docker.io"), name.WithDefaultTag("latest"))
	if err != nil {
		return Image{}, false
	}
	repo := ref.Context().Name()
	tag := "latest"
	digest := ""
	if t, ok := ref.(name.Tag); ok {
		tag = t.TagStr()
	}
	if d, ok := ref.(name.Digest); ok {
		digest = d.DigestStr()
		tag = tagBeforeDigest(raw)
	}
	return Image{File: file, Image: raw, Repository: repo, Tag: tag, Digest: digest}, true
}

func tagBeforeDigest(raw string) string {
	namePart, _, _ := strings.Cut(raw, "@")
	lastSlash := strings.LastIndex(namePart, "/")
	lastColon := strings.LastIndex(namePart, ":")
	if lastColon > lastSlash {
		return namePart[lastColon+1:]
	}
	return ""
}

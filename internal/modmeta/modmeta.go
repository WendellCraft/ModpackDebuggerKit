// SPDX-FileCopyrightText: 2026 wendellmeset
// SPDX-License-Identifier: GPL-3.0-or-later

// Package modmeta scans a mods folder and extracts dependency metadata from the
// jars themselves, without any network access.
package modmeta

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

type Loader string

const (
	LoaderFabric      Loader = "FABRIC"
	LoaderQuilt       Loader = "QUILT"
	LoaderForge       Loader = "FORGE"
	LoaderNeoForge    Loader = "NEOFORGE"
	LoaderLegacyForge Loader = "LEGACY_FORGE"
	LoaderUnknown     Loader = "UNKNOWN"
)

type DepRef struct {
	ModID        string
	VersionRange string
	Required     bool
}

type ModInfo struct {
	ModID    string
	Version  string
	Loader   Loader
	Depends  []DepRef
	Breaks   []DepRef
	FileName string
	IsNested bool
}

type MissingDep struct {
	FromModID    string
	FromFile     string
	MissingModID string
	VersionRange string
}

type Warning struct {
	FileName string
	Reason   string
}

type Result struct {
	Mods         []ModInfo
	ModIDToFile  map[string]string
	Dependencies map[string][]string
	Missing      []MissingDep
	Warnings     []Warning
}

const (
	maxNestedDepth = 3
	maxEntrySize   = 16 << 20
	// 48MB：单条目 16MB 上限 × 单个 jar 内嵌模组数量的合理上限（3 个）。
	maxNestedTotalSize = 48 << 20
)

var reservedModIDs = map[string]bool{
	"minecraft":             true,
	"java":                  true,
	"fabricloader":          true,
	"forge":                 true,
	"neoforge":              true,
	"quilt_loader":          true,
	"quilted_fabric_loader": true,
}

// ScanDir reads every jar directly inside modsDir and returns the dependency
// graph expressed with local jar file names. A broken jar only produces a
// Warning; only an unreadable modsDir is reported as an error.
func ScanDir(modsDir string) (*Result, error) {
	return scanDir(modsDir, nil)
}

// ScanDirWithCancel behaves like ScanDir but calls shouldStop before every jar
// so callers can abort a long scan. When it returns true the scan stops early
// and the partial result is returned. The callback must be read-only,
// side-effect-free, and safe to call at high frequency.
func ScanDirWithCancel(modsDir string, shouldStop func() bool) (*Result, error) {
	return scanDir(modsDir, shouldStop)
}

func scanDir(modsDir string, shouldStop func() bool) (*Result, error) {
	info, err := os.Stat(modsDir)
	if err != nil {
		return nil, fmt.Errorf("无法访问模组目录 %s: %w", modsDir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("模组目录不是文件夹: %s", modsDir)
	}

	entries, err := os.ReadDir(modsDir)
	if err != nil {
		return nil, fmt.Errorf("无法读取模组目录 %s: %w", modsDir, err)
	}

	var jarFiles []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.EqualFold(filepath.Ext(e.Name()), ".jar") {
			jarFiles = append(jarFiles, e.Name())
		}
	}
	sort.Strings(jarFiles)

	res := &Result{
		Mods:         []ModInfo{},
		ModIDToFile:  make(map[string]string),
		Dependencies: make(map[string][]string),
		Missing:      []MissingDep{},
		Warnings:     []Warning{},
	}

	visited := make(map[string]bool)
	for _, jar := range jarFiles {
		if shouldStop != nil && shouldStop() {
			break
		}
		scanDiskJar(filepath.Join(modsDir, jar), jar, 0, visited, res)
	}

	buildDependencies(res)
	return res, nil
}

func scanDiskJar(path, fileName string, depth int, visited map[string]bool, res *Result) {
	if visited[fileName] {
		return
	}
	visited[fileName] = true

	zr, err := zip.OpenReader(path)
	if err != nil {
		res.Warnings = append(res.Warnings, Warning{
			FileName: fileName,
			Reason:   "无法读取 jar: " + err.Error(),
		})
		return
	}
	defer zr.Close()

	processZip(&zr.Reader, fileName, fileName, false, depth, visited, res)
}

func scanNestedJar(data []byte, fileName, parentPath, internalPath string, depth int, visited map[string]bool, res *Result) {
	pathKey := parentPath + "!" + internalPath
	if visited[pathKey] {
		return
	}
	visited[pathKey] = true

	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		res.Warnings = append(res.Warnings, Warning{
			FileName: pathKey,
			Reason:   "无法读取内嵌 jar: " + err.Error(),
		})
		return
	}

	processZip(zr, fileName, pathKey, true, depth, visited, res)
}

func processZip(zr *zip.Reader, fileName, pathKey string, nested bool, depth int, visited map[string]bool, res *Result) {
	files := make(map[string]*zip.File, len(zr.File))
	for _, f := range zr.File {
		files[f.Name] = f
	}

	var (
		mods        []ModInfo
		nestedPaths []string
	)

	switch {
	case files["fabric.mod.json"] != nil:
		mods, nestedPaths = parseFabricFile(files["fabric.mod.json"], pathKey, res)
	case files["META-INF/neoforge.mods.toml"] != nil:
		mods = parseForgeFile(files["META-INF/neoforge.mods.toml"], LoaderNeoForge, pathKey, fileName, res)
		nestedPaths = jarJarEntries(files)
	case files["META-INF/mods.toml"] != nil:
		mods = parseForgeFile(files["META-INF/mods.toml"], LoaderForge, pathKey, fileName, res)
		nestedPaths = jarJarEntries(files)
	case files["mcmod.info"] != nil:
		mods = parseLegacyFile(files["mcmod.info"], pathKey, res)
	default:
		// Fat wrapper jars (for example kotlinforforge-*-all.jar and
		// Connector-*.jar) keep the real mod metadata only inside
		// META-INF/jarjar/. Scan those nested jars instead of reporting the
		// wrapper itself as an unknown mod.
		nestedPaths = jarJarEntries(files)
		if len(nestedPaths) == 0 && !nested {
			res.Warnings = append(res.Warnings, Warning{
				FileName: pathKey,
				Reason:   "未找到可识别的模组元数据",
			})
			mods = []ModInfo{{Loader: LoaderUnknown}}
		}
	}

	for i := range mods {
		mods[i].FileName = fileName
		mods[i].IsNested = nested
	}
	res.Mods = append(res.Mods, mods...)
	for _, mod := range mods {
		registerModID(res, mod)
	}

	if depth >= maxNestedDepth {
		return
	}
	var nestedRead int64
	for _, name := range nestedPaths {
		f, ok := files[name]
		if !ok {
			res.Warnings = append(res.Warnings, Warning{
				FileName: pathKey,
				Reason:   "内嵌 jar 不存在: " + name,
			})
			continue
		}
		remaining := int64(maxNestedTotalSize) - nestedRead
		if remaining <= 0 {
			res.Warnings = append(res.Warnings, Warning{
				FileName: pathKey,
				Reason:   "内嵌 jar 总量超过上限，已跳过: " + name,
			})
			break
		}
		limit := int64(maxEntrySize)
		if remaining < limit {
			limit = remaining
		}
		data, err := readZipFile(f, limit)
		if err != nil {
			res.Warnings = append(res.Warnings, Warning{
				FileName: pathKey,
				Reason:   "读取内嵌 jar 失败: " + name + ": " + err.Error(),
			})
			continue
		}
		nestedRead += int64(len(data))
		scanNestedJar(data, fileName, pathKey, name, depth+1, visited, res)
	}
}

func registerModID(res *Result, mod ModInfo) {
	if mod.ModID == "" {
		return
	}
	key := strings.ToLower(mod.ModID)
	if existing, ok := res.ModIDToFile[key]; ok {
		if existing != mod.FileName {
			res.Warnings = append(res.Warnings, Warning{
				FileName: mod.FileName,
				Reason:   fmt.Sprintf("modId 冲突: %s 已由 %s 注册", key, existing),
			})
		}
		return
	}
	res.ModIDToFile[key] = mod.FileName
}

func lookupModFile(known map[string]string, modID string) (string, bool) {
	key := strings.ToLower(modID)
	if file, ok := known[key]; ok {
		return file, true
	}
	// Forge mod ids use underscores while Fabric ids use hyphens. Connector
	// translates one form to the other, so accept both when the exact id is
	// not registered.
	if alt := strings.ReplaceAll(key, "-", "_"); alt != key {
		if file, ok := known[alt]; ok {
			return file, true
		}
	}
	if alt := strings.ReplaceAll(key, "_", "-"); alt != key {
		if file, ok := known[alt]; ok {
			return file, true
		}
	}
	return "", false
}

func buildDependencies(res *Result) {
	byFile := make(map[string]map[string]bool)
	seenMissing := make(map[MissingDep]bool)

	for _, mod := range res.Mods {
		for _, dep := range mod.Depends {
			if reservedModIDs[strings.ToLower(dep.ModID)] {
				continue
			}
			target, ok := lookupModFile(res.ModIDToFile, dep.ModID)
			if !ok {
				if dep.Required {
					missing := MissingDep{
						FromModID:    mod.ModID,
						FromFile:     mod.FileName,
						MissingModID: dep.ModID,
						VersionRange: dep.VersionRange,
					}
					if !seenMissing[missing] {
						seenMissing[missing] = true
						res.Missing = append(res.Missing, missing)
					}
				} else {
					res.Warnings = append(res.Warnings, Warning{
						FileName: mod.FileName,
						Reason:   "可选依赖未找到: " + dep.ModID,
					})
				}
				continue
			}
			if mod.IsNested {
				continue
			}
			if target == mod.FileName {
				continue
			}
			if byFile[mod.FileName] == nil {
				byFile[mod.FileName] = make(map[string]bool)
			}
			byFile[mod.FileName][target] = true
		}
	}

	for file, set := range byFile {
		deps := make([]string, 0, len(set))
		for dep := range set {
			deps = append(deps, dep)
		}
		sort.Strings(deps)
		res.Dependencies[file] = deps
	}

	sort.Slice(res.Missing, func(i, j int) bool {
		a, b := res.Missing[i], res.Missing[j]
		if a.FromFile != b.FromFile {
			return a.FromFile < b.FromFile
		}
		if a.FromModID != b.FromModID {
			return a.FromModID < b.FromModID
		}
		if a.MissingModID != b.MissingModID {
			return a.MissingModID < b.MissingModID
		}
		return a.VersionRange < b.VersionRange
	})
}

type fabricMetadata struct {
	ID      json.RawMessage            `json:"id"`
	Version json.RawMessage            `json:"version"`
	Depends map[string]json.RawMessage `json:"depends"`
	Breaks  map[string]json.RawMessage `json:"breaks"`
	Jars    []fabricJarEntry           `json:"jars"`
}

type fabricJarEntry struct {
	File string `json:"file"`
}

func parseFabricFile(f *zip.File, pathKey string, res *Result) ([]ModInfo, []string) {
	loader := LoaderFabric
	data, err := readZipFile(f, maxEntrySize)
	if err != nil {
		res.Warnings = append(res.Warnings, Warning{
			FileName: pathKey,
			Reason:   "读取 fabric.mod.json 失败: " + err.Error(),
		})
		return []ModInfo{{Loader: loader}}, nil
	}
	data = stripBOM(data)

	var top map[string]json.RawMessage
	if json.Unmarshal(data, &top) == nil {
		if _, ok := top["quilt_loader"]; ok {
			loader = LoaderQuilt
		}
		if _, ok := top["quilt"]; ok {
			loader = LoaderQuilt
		}
	}

	var meta fabricMetadata
	if err := json.Unmarshal(data, &meta); err != nil {
		res.Warnings = append(res.Warnings, Warning{
			FileName: pathKey,
			Reason:   "解析 fabric.mod.json 失败: " + err.Error(),
		})
		return []ModInfo{{Loader: loader}}, nil
	}

	mod := ModInfo{
		ModID:   rawString(meta.ID),
		Version: rawString(meta.Version),
		Loader:  loader,
		Depends: parseFabricDeps(meta.Depends, pathKey, res),
		Breaks:  parseFabricDeps(meta.Breaks, pathKey, res),
	}

	var nested []string
	for _, jar := range meta.Jars {
		if jar.File != "" {
			nested = append(nested, jar.File)
		}
	}
	return []ModInfo{mod}, nested
}

func parseFabricDeps(raw map[string]json.RawMessage, pathKey string, res *Result) []DepRef {
	if len(raw) == 0 {
		return nil
	}
	ids := make([]string, 0, len(raw))
	for id := range raw {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	deps := make([]DepRef, 0, len(ids))
	for _, id := range ids {
		ref := DepRef{ModID: id, Required: true}
		value := bytes.TrimSpace(raw[id])
		if len(value) > 0 && value[0] == '{' {
			var obj struct {
				Version  json.RawMessage `json:"version"`
				Required *bool           `json:"required"`
			}
			if err := json.Unmarshal(value, &obj); err == nil {
				ref.VersionRange = rawString(obj.Version)
				if obj.Required != nil {
					ref.Required = *obj.Required
				}
			} else {
				res.Warnings = append(res.Warnings, Warning{
					FileName: pathKey,
					Reason:   "invalid dependency object for " + id,
				})
			}
		} else {
			ref.VersionRange = rawString(value)
		}
		deps = append(deps, ref)
	}
	return deps
}

func rawString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return strings.Join(list, " || ")
	}
	return strings.Trim(string(raw), `"`)
}

type forgeMetadata struct {
	Mods         []forgeMod            `toml:"mods"`
	Dependencies map[string][]forgeDep `toml:"dependencies"`
}

type forgeMod struct {
	ModID    string   `toml:"modId"`
	Version  string   `toml:"version"`
	Provides []string `toml:"provides"`
}

type forgeDep struct {
	ModID        string `toml:"modId"`
	VersionRange string `toml:"versionRange"`
	Mandatory    *bool  `toml:"mandatory"`
	Ordering     string `toml:"ordering"`
}

func parseForgeFile(f *zip.File, loader Loader, pathKey, fileName string, res *Result) []ModInfo {
	data, err := readZipFile(f, maxEntrySize)
	if err != nil {
		res.Warnings = append(res.Warnings, Warning{
			FileName: pathKey,
			Reason:   "读取模组 TOML 失败: " + err.Error(),
		})
		return []ModInfo{{Loader: loader}}
	}
	data = stripBOM(data)

	var meta forgeMetadata
	if err := toml.Unmarshal(data, &meta); err != nil {
		res.Warnings = append(res.Warnings, Warning{
			FileName: pathKey,
			Reason:   "解析模组 TOML 失败，已降级逐字段解析: " + err.Error(),
		})
		var raw map[string]any
		if mapErr := toml.Unmarshal(data, &raw); mapErr != nil {
			return []ModInfo{{Loader: loader}}
		}
		meta = forgeMetadataFromMap(raw)
	}

	if len(meta.Mods) == 0 {
		return []ModInfo{{Loader: loader}}
	}

	mods := make([]ModInfo, 0, len(meta.Mods))
	for _, entry := range meta.Mods {
		mod := ModInfo{
			ModID:   entry.ModID,
			Version: entry.Version,
			Loader:  loader,
		}
		for _, dep := range meta.Dependencies[entry.ModID] {
			if dep.ModID == "" {
				continue
			}
			if strings.EqualFold(dep.ModID, "minecraft") || strings.EqualFold(dep.ModID, "java") {
				continue
			}
			required := true
			if dep.Mandatory != nil {
				required = *dep.Mandatory
			}
			mod.Depends = append(mod.Depends, DepRef{
				ModID:        dep.ModID,
				VersionRange: dep.VersionRange,
				Required:     required,
			})
		}
		for _, provided := range entry.Provides {
			if provided == "" || strings.EqualFold(provided, entry.ModID) {
				continue
			}
			registerModID(res, ModInfo{ModID: provided, FileName: fileName})
		}
		mods = append(mods, mod)
	}
	return mods
}

// forgeMetadataFromMap rebuilds the parts of mods.toml that can be read with
// per-field type assertions. It is used when strict decoding fails because one
// unrelated field has the wrong type, so the rest of the metadata is kept.
func forgeMetadataFromMap(raw map[string]any) forgeMetadata {
	var meta forgeMetadata

	for _, item := range asAnySlice(raw["mods"]) {
		entry, ok := item.(map[string]any)
		if !ok {
			continue
		}
		mod := forgeMod{}
		if value, ok := entry["modId"].(string); ok {
			mod.ModID = value
		}
		if value, ok := entry["version"].(string); ok {
			mod.Version = value
		}
		for _, provided := range asAnySlice(entry["provides"]) {
			if value, ok := provided.(string); ok {
				mod.Provides = append(mod.Provides, value)
			}
		}
		meta.Mods = append(meta.Mods, mod)
	}

	dependencies, ok := raw["dependencies"].(map[string]any)
	if !ok {
		return meta
	}
	meta.Dependencies = make(map[string][]forgeDep, len(dependencies))
	for owner, listValue := range dependencies {
		var deps []forgeDep
		for _, item := range asAnySlice(listValue) {
			entry, ok := item.(map[string]any)
			if !ok {
				continue
			}
			dep := forgeDep{}
			if value, ok := entry["modId"].(string); ok {
				dep.ModID = value
			}
			if value, ok := entry["versionRange"].(string); ok {
				dep.VersionRange = value
			}
			if value, ok := entry["mandatory"].(bool); ok {
				required := value
				dep.Mandatory = &required
			}
			if value, ok := entry["ordering"].(string); ok {
				dep.Ordering = value
			}
			deps = append(deps, dep)
		}
		meta.Dependencies[owner] = deps
	}
	return meta
}

func asAnySlice(value any) []any {
	switch slice := value.(type) {
	case []any:
		return slice
	case []map[string]any:
		out := make([]any, len(slice))
		for i := range slice {
			out[i] = slice[i]
		}
		return out
	case []string:
		out := make([]any, len(slice))
		for i := range slice {
			out[i] = slice[i]
		}
		return out
	}
	return nil
}

type legacyMod struct {
	ModID        string   `json:"modid"`
	Version      string   `json:"version"`
	Dependencies []string `json:"dependencies"`
	RequiredMods []string `json:"requiredMods"`
}

func parseLegacyFile(f *zip.File, pathKey string, res *Result) []ModInfo {
	data, err := readZipFile(f, maxEntrySize)
	if err != nil {
		res.Warnings = append(res.Warnings, Warning{
			FileName: pathKey,
			Reason:   "读取 mcmod.info 失败: " + err.Error(),
		})
		return []ModInfo{{Loader: LoaderLegacyForge}}
	}
	data = stripBOM(data)

	trimmed := bytes.TrimSpace(data)
	var entries []legacyMod
	if len(trimmed) > 0 && trimmed[0] == '[' {
		if err := json.Unmarshal(trimmed, &entries); err != nil {
			res.Warnings = append(res.Warnings, Warning{
				FileName: pathKey,
				Reason:   "解析 mcmod.info 失败: " + err.Error(),
			})
			return []ModInfo{{Loader: LoaderLegacyForge}}
		}
	} else {
		var wrapper struct {
			ModList []legacyMod `json:"modList"`
		}
		if err := json.Unmarshal(trimmed, &wrapper); err != nil {
			res.Warnings = append(res.Warnings, Warning{
				FileName: pathKey,
				Reason:   "解析 mcmod.info 失败: " + err.Error(),
			})
			return []ModInfo{{Loader: LoaderLegacyForge}}
		}
		entries = wrapper.ModList
	}

	mods := make([]ModInfo, 0, len(entries))
	for _, entry := range entries {
		mod := ModInfo{
			ModID:   entry.ModID,
			Version: entry.Version,
			Loader:  LoaderLegacyForge,
		}
		for _, rawID := range append(append([]string{}, entry.Dependencies...), entry.RequiredMods...) {
			id := normalizeLegacyDep(rawID)
			if id == "" {
				continue
			}
			mod.Depends = append(mod.Depends, DepRef{ModID: id, Required: true})
		}
		mods = append(mods, mod)
	}
	return mods
}

func normalizeLegacyDep(id string) string {
	id = strings.TrimSpace(id)
	if idx := strings.Index(id, ":"); idx >= 0 {
		id = strings.TrimSpace(id[idx+1:])
	}
	return id
}

func jarJarEntries(files map[string]*zip.File) []string {
	var names []string
	for name := range files {
		if strings.HasPrefix(name, "META-INF/jarjar/") && strings.HasSuffix(strings.ToLower(name), ".jar") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func readZipFile(f *zip.File, limit int64) ([]byte, error) {
	if f.UncompressedSize64 > uint64(limit) {
		return nil, fmt.Errorf("条目大小 %d 超过 %d 字节上限", f.UncompressedSize64, limit)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()

	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("条目大小超过 %d 字节上限", limit)
	}
	return data, nil
}

func stripBOM(data []byte) []byte {
	return bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
}

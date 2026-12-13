// SPDX-FileCopyrightText: 2026 wendellmeset
// SPDX-License-Identifier: GPL-3.0-or-later

package modmeta

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func buildJar(t *testing.T, entries map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatalf("创建 zip 条目 %s 失败: %v", name, err)
		}
		if _, err := w.Write(entries[name]); err != nil {
			t.Fatalf("写入 zip 条目 %s 失败: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("关闭 zip 失败: %v", err)
	}
	return buf.Bytes()
}

func writeJar(t *testing.T, dir, name string, entries map[string][]byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), buildJar(t, entries), 0644); err != nil {
		t.Fatalf("写入 %s 失败: %v", name, err)
	}
}

func findMod(t *testing.T, res *Result, modID string) ModInfo {
	t.Helper()
	for _, mod := range res.Mods {
		if mod.ModID == modID {
			return mod
		}
	}
	t.Fatalf("未找到 modId %q", modID)
	return ModInfo{}
}

func TestScanDirFabricChain(t *testing.T) {
	dir := t.TempDir()
	writeJar(t, dir, "a.jar", map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"moda","version":"1.0.0","depends":{"modb":">=1.0","minecraft":"1.20.1"}}`),
	})
	writeJar(t, dir, "b.jar", map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"modb","version":"2.0.0","depends":{"modc":{"version":">=2.0","required":true}}}`),
	})
	writeJar(t, dir, "c.jar", map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"modc","version":"3.0.0"}`),
	})

	res, err := ScanDir(dir)
	if err != nil {
		t.Fatalf("ScanDir 返回错误: %v", err)
	}
	want := map[string][]string{
		"a.jar": {"b.jar"},
		"b.jar": {"c.jar"},
	}
	if !reflect.DeepEqual(res.Dependencies, want) {
		t.Fatalf("Dependencies = %#v, want %#v", res.Dependencies, want)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("Warnings = %#v, want 0", res.Warnings)
	}
	if len(res.Missing) != 0 {
		t.Fatalf("Missing = %#v, want 0", res.Missing)
	}
	if got := res.ModIDToFile["moda"]; got != "a.jar" {
		t.Fatalf("ModIDToFile[moda] = %q, want a.jar", got)
	}
}

func TestFabricDependencyShapes(t *testing.T) {
	tests := []struct {
		name         string
		depends      string
		withLib      bool
		wantDeps     []string
		wantRange    string
		wantWarnings int
		wantMissing  int
	}{
		{
			name:         "string form",
			depends:      `{"lib":"1.0"}`,
			withLib:      true,
			wantDeps:     []string{"lib.jar"},
			wantRange:    "1.0",
			wantWarnings: 0,
			wantMissing:  0,
		},
		{
			name:         "object form",
			depends:      `{"lib":{"version":"2.0","required":true},"opt":{"version":"*","required":false}}`,
			withLib:      true,
			wantDeps:     []string{"lib.jar"},
			wantRange:    "2.0",
			wantWarnings: 1,
			wantMissing:  0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			writeJar(t, dir, "depender.jar", map[string][]byte{
				"fabric.mod.json": []byte(`{"id":"depender","version":"1.0","depends":` + tt.depends + `}`),
			})
			if tt.withLib {
				writeJar(t, dir, "lib.jar", map[string][]byte{
					"fabric.mod.json": []byte(`{"id":"lib","version":"1.0"}`),
				})
			}

			res, err := ScanDir(dir)
			if err != nil {
				t.Fatalf("ScanDir 返回错误: %v", err)
			}
			if got := res.Dependencies["depender.jar"]; !reflect.DeepEqual(got, tt.wantDeps) {
				t.Fatalf("Dependencies[depender.jar] = %#v, want %#v", got, tt.wantDeps)
			}
			if len(res.Warnings) != tt.wantWarnings {
				t.Fatalf("Warnings = %#v, want %d", res.Warnings, tt.wantWarnings)
			}
			if len(res.Missing) != tt.wantMissing {
				t.Fatalf("Missing = %#v, want %d", res.Missing, tt.wantMissing)
			}
			mod := findMod(t, res, "depender")
			if len(mod.Depends) == 0 || mod.Depends[0].VersionRange != tt.wantRange {
				t.Fatalf("Depends = %#v, want first VersionRange %q", mod.Depends, tt.wantRange)
			}
		})
	}
}

func TestRequiredDependencyMissing(t *testing.T) {
	dir := t.TempDir()
	writeJar(t, dir, "a.jar", map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"moda","version":"1.0","depends":{"modb":">=1.0"}}`),
	})

	res, err := ScanDir(dir)
	if err != nil {
		t.Fatalf("ScanDir 返回错误: %v", err)
	}
	want := []MissingDep{{
		FromModID:    "moda",
		FromFile:     "a.jar",
		MissingModID: "modb",
		VersionRange: ">=1.0",
	}}
	if !reflect.DeepEqual(res.Missing, want) {
		t.Fatalf("Missing = %#v, want %#v", res.Missing, want)
	}
	if _, ok := res.Dependencies["a.jar"]; ok {
		t.Fatalf("缺失依赖不应写入 Dependencies: %#v", res.Dependencies)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("Warnings = %#v, want 0", res.Warnings)
	}
}

func TestOptionalDependencyMissing(t *testing.T) {
	dir := t.TempDir()
	writeJar(t, dir, "a.jar", map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"moda","version":"1.0","depends":{"modx":{"version":"1.0","required":false}}}`),
	})

	res, err := ScanDir(dir)
	if err != nil {
		t.Fatalf("ScanDir 返回错误: %v", err)
	}
	if len(res.Missing) != 0 {
		t.Fatalf("Missing = %#v, want 0", res.Missing)
	}
	if len(res.Warnings) != 1 {
		t.Fatalf("Warnings = %#v, want 1", res.Warnings)
	}
	if got, want := res.Warnings[0].Reason, "可选依赖未找到: modx"; got != want {
		t.Fatalf("Warning.Reason = %q, want %q", got, want)
	}
	if len(res.Dependencies) != 0 {
		t.Fatalf("Dependencies = %#v, want empty", res.Dependencies)
	}
}

func TestForgeTomlParsing(t *testing.T) {
	dir := t.TempDir()
	writeJar(t, dir, "a.jar", map[string][]byte{
		"META-INF/mods.toml": []byte(`modLoader="javafml"
loaderVersion="[40,)"
license="MIT"
[[mods]]
modId="forgemod"
version="1.0.0"
[[dependencies.forgemod]]
modId="minecraft"
mandatory=true
versionRange="[1.20,1.21)"
ordering="NONE"
[[dependencies.forgemod]]
modId="java"
mandatory=true
versionRange="[17,)"
ordering="NONE"
[[dependencies.forgemod]]
modId="bmod"
mandatory=true
versionRange="[1.0,2.0)"
ordering="NONE"
`),
	})
	writeJar(t, dir, "b.jar", map[string][]byte{
		"META-INF/mods.toml": []byte(`[[mods]]
modId="bmod"
version="1.5.0"
`),
	})

	res, err := ScanDir(dir)
	if err != nil {
		t.Fatalf("ScanDir 返回错误: %v", err)
	}
	if got, want := res.Dependencies["a.jar"], []string{"b.jar"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Dependencies[a.jar] = %#v, want %#v", got, want)
	}
	mod := findMod(t, res, "forgemod")
	if mod.Loader != LoaderForge {
		t.Fatalf("Loader = %q, want %q", mod.Loader, LoaderForge)
	}
	if len(mod.Depends) != 1 || mod.Depends[0].ModID != "bmod" {
		t.Fatalf("Depends = %#v, want only bmod", mod.Depends)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("Warnings = %#v, want 0", res.Warnings)
	}
}

func TestJarInJarNestedDependency(t *testing.T) {
	dir := t.TempDir()
	inner := buildJar(t, map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"innermod","version":"2.0"}`),
	})
	writeJar(t, dir, "outer.jar", map[string][]byte{
		"fabric.mod.json":         []byte(`{"id":"outermod","version":"1.0","jars":[{"file":"META-INF/jars/inner.jar"}]}`),
		"META-INF/jars/inner.jar": inner,
	})
	writeJar(t, dir, "depender.jar", map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"dependermod","version":"1.0","depends":{"innermod":">=2.0"}}`),
	})

	res, err := ScanDir(dir)
	if err != nil {
		t.Fatalf("ScanDir 返回错误: %v", err)
	}
	if got, want := res.Dependencies["depender.jar"], []string{"outer.jar"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Dependencies[depender.jar] = %#v, want %#v", got, want)
	}
	if got := res.ModIDToFile["innermod"]; got != "outer.jar" {
		t.Fatalf("ModIDToFile[innermod] = %q, want outer.jar", got)
	}
	if _, ok := res.Dependencies["outer.jar"]; ok {
		t.Fatalf("内嵌模组不应作为 Dependencies 的 key: %#v", res.Dependencies)
	}
	innerMod := findMod(t, res, "innermod")
	if !innerMod.IsNested || innerMod.FileName != "outer.jar" {
		t.Fatalf("内嵌模组信息错误: %#v", innerMod)
	}
}

func TestBrokenJarAndUnknownMetadata(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "broken.jar"), []byte("this is not a zip file"), 0644); err != nil {
		t.Fatalf("写入损坏 jar 失败: %v", err)
	}
	writeJar(t, dir, "lib.jar", map[string][]byte{
		"META-INF/MANIFEST.MF": []byte("Manifest-Version: 1.0\n"),
	})

	res, err := ScanDir(dir)
	if err != nil {
		t.Fatalf("ScanDir 不应返回错误: %v", err)
	}
	if len(res.Warnings) != 2 {
		t.Fatalf("Warnings = %#v, want 2", res.Warnings)
	}
}

func TestScanDirDeterministic(t *testing.T) {
	dir := t.TempDir()
	writeJar(t, dir, "a.jar", map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"moda","version":"1.0","depends":{"modb":">=1","ghost":">=2"}}`),
	})
	writeJar(t, dir, "b.jar", map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"modb","version":"2.0"}`),
	})
	writeJar(t, dir, "dup1.jar", map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"dupe","version":"1.0"}`),
	})
	writeJar(t, dir, "dup2.jar", map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"dupe","version":"2.0"}`),
	})

	first, err := ScanDir(dir)
	if err != nil {
		t.Fatalf("第一次 ScanDir 返回错误: %v", err)
	}
	second, err := ScanDir(dir)
	if err != nil {
		t.Fatalf("第二次 ScanDir 返回错误: %v", err)
	}

	if !reflect.DeepEqual(first.Dependencies, second.Dependencies) {
		t.Fatalf("Dependencies 不一致: %#v vs %#v", first.Dependencies, second.Dependencies)
	}
	if !reflect.DeepEqual(first.ModIDToFile, second.ModIDToFile) {
		t.Fatalf("ModIDToFile 不一致: %#v vs %#v", first.ModIDToFile, second.ModIDToFile)
	}
	if !reflect.DeepEqual(first.Missing, second.Missing) {
		t.Fatalf("Missing 不一致: %#v vs %#v", first.Missing, second.Missing)
	}
}

func TestForgeTomlWithCommentsAndCRLF(t *testing.T) {
	raw := `# 顶部注释
modLoader = "javafml" # 行内注释
loaderVersion = "[40,)"
license = '''MIT License
Copyright (c) 2026'''
authors = [
  "someone",
  "another",
]
[[mods]]
modId = "tomlmod"
version = "1.0.0"
description = '''多行
描述'''
[[dependencies.tomlmod]]
modId = "minecraft"
mandatory = true
versionRange = "[1.20,1.21)"
[[dependencies.tomlmod]]
modId = "libmod" # 行内注释
versionRange = "[1.0,2.0)"
ordering = "NONE"
`
	tomlText := strings.ReplaceAll(raw, "\n", "\r\n")

	dir := t.TempDir()
	writeJar(t, dir, "toml.jar", map[string][]byte{
		"META-INF/mods.toml": []byte(tomlText),
	})
	writeJar(t, dir, "lib.jar", map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"libmod","version":"1.5.0"}`),
	})

	res, err := ScanDir(dir)
	if err != nil {
		t.Fatalf("ScanDir 返回错误: %v", err)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("Warnings = %#v, want 0", res.Warnings)
	}
	if got, want := res.Dependencies["toml.jar"], []string{"lib.jar"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Dependencies[toml.jar] = %#v, want %#v", got, want)
	}
	mod := findMod(t, res, "tomlmod")
	if len(mod.Depends) != 1 || mod.Depends[0].VersionRange != "[1.0,2.0)" || !mod.Depends[0].Required {
		t.Fatalf("Depends = %#v, want libmod required with range [1.0,2.0)", mod.Depends)
	}
}

func TestModIDConflictKeepsFirstByFileName(t *testing.T) {
	dir := t.TempDir()
	writeJar(t, dir, "z.jar", map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"dupe","version":"2.0"}`),
	})
	writeJar(t, dir, "a.jar", map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"dupe","version":"1.0"}`),
	})

	res, err := ScanDir(dir)
	if err != nil {
		t.Fatalf("ScanDir 返回错误: %v", err)
	}
	if got := res.ModIDToFile["dupe"]; got != "a.jar" {
		t.Fatalf("ModIDToFile[dupe] = %q, want a.jar", got)
	}
	found := false
	for _, warning := range res.Warnings {
		if strings.Contains(warning.Reason, "modId 冲突") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("未记录 modId 冲突 Warning: %#v", res.Warnings)
	}
}

func TestForgeTomlTypeErrorFallsBack(t *testing.T) {
	dir := t.TempDir()
	writeJar(t, dir, "toml.jar", map[string][]byte{
		"META-INF/mods.toml": []byte(`[[mods]]
modId = "tolmod"
version = "1.0.0"
[[dependencies.tolmod]]
modId = "libmod"
versionRange = 123
mandatory = true
`),
	})
	writeJar(t, dir, "lib.jar", map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"libmod","version":"1.0"}`),
	})

	res, err := ScanDir(dir)
	if err != nil {
		t.Fatalf("ScanDir 返回错误: %v", err)
	}
	if got, want := res.Dependencies["toml.jar"], []string{"lib.jar"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Dependencies[toml.jar] = %#v, want %#v", got, want)
	}
	if got := res.ModIDToFile["tolmod"]; got != "toml.jar" {
		t.Fatalf("ModIDToFile[tolmod] = %q, want toml.jar", got)
	}
	if len(res.Warnings) == 0 {
		t.Fatalf("降级解析应至少产生一条 Warning")
	}
	if len(res.Missing) != 0 {
		t.Fatalf("Missing = %#v, want 0", res.Missing)
	}
}

func TestLegacyDependencyPrefix(t *testing.T) {
	dir := t.TempDir()
	writeJar(t, dir, "legacy.jar", map[string][]byte{
		"mcmod.info": []byte(`[{"modid":"legacymod","version":"1.0","dependencies":["required-after:BuildCraft","after:MissingLib"]}]`),
	})
	writeJar(t, dir, "buildcraft.jar", map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"buildcraft","version":"7.0"}`),
	})

	res, err := ScanDir(dir)
	if err != nil {
		t.Fatalf("ScanDir 返回错误: %v", err)
	}
	if got, want := res.Dependencies["legacy.jar"], []string{"buildcraft.jar"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Dependencies[legacy.jar] = %#v, want %#v", got, want)
	}
	found := false
	for _, missing := range res.Missing {
		if strings.Contains(missing.MissingModID, ":") {
			t.Fatalf("MissingModID 未剥离前缀: %#v", missing)
		}
		if missing.MissingModID == "MissingLib" {
			found = true
		}
	}
	if !found {
		t.Fatalf("Missing = %#v, 期望包含 MissingLib", res.Missing)
	}
}

func TestBOMHandling(t *testing.T) {
	bom := []byte{0xEF, 0xBB, 0xBF}
	dir := t.TempDir()
	writeJar(t, dir, "fabric-bom.jar", map[string][]byte{
		"fabric.mod.json": append(append([]byte{}, bom...), []byte(`{"id":"bommod","version":"1.0"}`)...),
	})
	writeJar(t, dir, "forge-bom.jar", map[string][]byte{
		"META-INF/mods.toml": append(append([]byte{}, bom...), []byte("[[mods]]\nmodId = \"forgebom\"\nversion = \"1.0\"\n")...),
	})

	res, err := ScanDir(dir)
	if err != nil {
		t.Fatalf("ScanDir 返回错误: %v", err)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("Warnings = %#v, want 0", res.Warnings)
	}
	if got := res.ModIDToFile["bommod"]; got != "fabric-bom.jar" {
		t.Fatalf("ModIDToFile[bommod] = %q, want fabric-bom.jar", got)
	}
	if got := res.ModIDToFile["forgebom"]; got != "forge-bom.jar" {
		t.Fatalf("ModIDToFile[forgebom] = %q, want forge-bom.jar", got)
	}
}

func TestModIDCaseInsensitive(t *testing.T) {
	dir := t.TempDir()
	writeJar(t, dir, "a.jar", map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"moda","version":"1.0","depends":{"ModB":"1.0"}}`),
	})
	writeJar(t, dir, "b.jar", map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"modb","version":"2.0"}`),
	})

	res, err := ScanDir(dir)
	if err != nil {
		t.Fatalf("ScanDir 返回错误: %v", err)
	}
	if got, want := res.Dependencies["a.jar"], []string{"b.jar"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Dependencies[a.jar] = %#v, want %#v", got, want)
	}
	if len(res.Missing) != 0 {
		t.Fatalf("Missing = %#v, want 0", res.Missing)
	}
}

func TestNestedRequiredDependencyMissing(t *testing.T) {
	dir := t.TempDir()
	inner := buildJar(t, map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"innermod","version":"2.0","depends":{"ghost":">=1.0"}}`),
	})
	writeJar(t, dir, "outer.jar", map[string][]byte{
		"fabric.mod.json":         []byte(`{"id":"outermod","version":"1.0","jars":[{"file":"META-INF/jars/inner.jar"}]}`),
		"META-INF/jars/inner.jar": inner,
	})

	res, err := ScanDir(dir)
	if err != nil {
		t.Fatalf("ScanDir 返回错误: %v", err)
	}
	want := MissingDep{
		FromModID:    "innermod",
		FromFile:     "outer.jar",
		MissingModID: "ghost",
		VersionRange: ">=1.0",
	}
	found := false
	for _, missing := range res.Missing {
		if missing == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("Missing = %#v, want %#v", res.Missing, want)
	}
	if _, ok := res.Dependencies["outer.jar"]; ok {
		t.Fatalf("内嵌模组不应作为 Dependencies 的 key: %#v", res.Dependencies)
	}
}

func TestFabricInvalidDependencyObjectWarning(t *testing.T) {
	dir := t.TempDir()
	writeJar(t, dir, "depender.jar", map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"depender","version":"1.0","depends":{"x":{"required":"yes"}}}`),
	})

	res, err := ScanDir(dir)
	if err != nil {
		t.Fatalf("ScanDir 返回错误: %v", err)
	}
	found := false
	for _, warning := range res.Warnings {
		if strings.Contains(warning.Reason, "invalid dependency object for x") {
			found = true
		}
	}
	if !found {
		t.Fatalf("Warnings = %#v, 期望包含 invalid dependency object for x", res.Warnings)
	}
}

func TestReadZipFileEntryLimit(t *testing.T) {
	jar := buildJar(t, map[string][]byte{
		"data.bin": bytes.Repeat([]byte("x"), 100),
	})
	zr, err := zip.NewReader(bytes.NewReader(jar), int64(len(jar)))
	if err != nil {
		t.Fatalf("zip.NewReader 失败: %v", err)
	}
	if _, err := readZipFile(zr.File[0], 10); err == nil {
		t.Fatalf("readZipFile 未拒绝超过上限的条目")
	}
}

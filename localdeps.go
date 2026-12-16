// SPDX-FileCopyrightText: 2026 wendellmeset
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync/atomic"

	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"modpackdebuggerkit/internal/modmeta"
)

var (
	localScanCancel  atomic.Bool
	localScanRunning atomic.Bool
)

// StartLocalDepScan scans the jar metadata of the selected mods folder and
// merges the result into the project dependencies. It complements the
// Modrinth-based sync with an offline source of dependency information.
func (a *App) StartLocalDepScan() {
	if !localScanRunning.CompareAndSwap(false, true) {
		return
	}
	go a.localDepScan()
}

// CancelLocalDepScan requests the currently running local dependency scan to
// stop before the next jar.
func (a *App) CancelLocalDepScan() {
	localScanCancel.Store(true)
}

func (a *App) localDepScan() {
	localScanCancel.Store(false)
	defer localScanRunning.Store(false)

	a.mu.Lock()
	modsDir := a.ProjectData.ModsDir
	activeScan := a.ActiveScan
	a.mu.Unlock()

	if activeScan {
		a.emitLog("A debug session is active; local dependency scan is unavailable.", LogWarning)
		wailsRuntime.EventsEmit(a.ctx, "sync-complete", nil)
		return
	}

	if modsDir == "" {
		a.emitLog("Error: Please select a mod folder first", LogError)
		wailsRuntime.EventsEmit(a.ctx, "sync-complete", nil)
		return
	}

	if localScanCancel.Load() {
		a.emitLog("Local dependency scan cancelled.", LogWarning)
		wailsRuntime.EventsEmit(a.ctx, "sync-complete", nil)
		return
	}

	entries, err := os.ReadDir(modsDir)
	if err != nil {
		a.emitLog("Error: Mod folder does not exist", LogError)
		wailsRuntime.EventsEmit(a.ctx, "sync-complete", nil)
		return
	}

	var jarFiles []string
	for _, e := range entries {
		if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ".jar") {
			jarFiles = append(jarFiles, e.Name())
		}
	}

	if len(jarFiles) == 0 {
		a.emitLog("No .jar files found in the mods folder.", LogWarning)
		wailsRuntime.EventsEmit(a.ctx, "sync-complete", nil)
		return
	}

	a.emitLog(fmt.Sprintf("Starting local dependency scan for %d mods...", len(jarFiles)), LogInfo)
	wailsRuntime.EventsEmit(a.ctx, "sync-progress", map[string]int{"current": 0, "total": len(jarFiles)})

	result, err := modmeta.ScanDirWithCancel(modsDir, localScanCancel.Load)
	if err != nil {
		a.emitLog(fmt.Sprintf("Error: %v", err), LogError)
		wailsRuntime.EventsEmit(a.ctx, "sync-complete", nil)
		return
	}

	if localScanCancel.Load() {
		a.emitLog("Local dependency scan cancelled.", LogWarning)
		wailsRuntime.EventsEmit(a.ctx, "sync-complete", nil)
		return
	}

	wailsRuntime.EventsEmit(a.ctx, "sync-progress", map[string]int{"current": len(jarFiles), "total": len(jarFiles)})

	for _, warning := range result.Warnings {
		a.emitLog(fmt.Sprintf("%s: %s", warning.FileName, warning.Reason), LogWarning)
	}
	for _, missing := range result.Missing {
		if missing.VersionRange == "" {
			a.emitLog(fmt.Sprintf("Missing dependency: %s required by %s", missing.MissingModID, missing.FromFile), LogWarning)
		} else {
			a.emitLog(fmt.Sprintf("Missing dependency: %s (version range %s) required by %s", missing.MissingModID, missing.VersionRange, missing.FromFile), LogWarning)
		}
	}

	scanned := make(map[string]bool, len(result.Mods))
	for _, mod := range result.Mods {
		if mod.Loader == modmeta.LoaderUnknown {
			continue
		}
		scanned[mod.FileName] = true
	}

	a.mu.Lock()
	if a.ProjectData.Dependencies == nil {
		a.ProjectData.Dependencies = make(map[string][]string)
	}
	previous := make(map[string][]string)
	for key, deps := range a.ProjectData.Dependencies {
		if !scanned[key] {
			continue
		}
		previous[key] = append([]string{}, deps...)
	}
	written := 0
	for jar, deps := range result.Dependencies {
		written++
		old := a.ProjectData.Dependencies[jar]
		if slices.Equal(old, deps) {
			continue
		}
		a.ProjectData.Dependencies[jar] = append([]string{}, deps...)
		a.ProjectModified = true
	}
	a.mu.Unlock()

	previousKeys := make([]string, 0, len(previous))
	for key := range previous {
		previousKeys = append(previousKeys, key)
	}
	sort.Strings(previousKeys)
	for _, jar := range previousKeys {
		localSet := make(map[string]bool, len(result.Dependencies[jar]))
		for _, dep := range result.Dependencies[jar] {
			localSet[dep] = true
		}
		var diffs []string
		seen := make(map[string]bool)
		for _, dep := range previous[jar] {
			if localSet[dep] || seen[dep] {
				continue
			}
			seen[dep] = true
			diffs = append(diffs, dep)
		}
		if len(diffs) == 0 {
			continue
		}
		sort.Strings(diffs)
		a.emitLog(fmt.Sprintf("Dependency divergence: %s declares %s in the previous state, not declared in local metadata", jar, joinStrings(diffs, ", ")), LogWarning)
	}

	a.updateHangingLibraries()
	a.emitLog(fmt.Sprintf("Local dependency scan complete: N=%d M=%d W=%d K=%d", len(result.Mods), written, len(result.Warnings), len(result.Missing)), LogSuccess)
	wailsRuntime.EventsEmit(a.ctx, "sync-complete", nil)
}

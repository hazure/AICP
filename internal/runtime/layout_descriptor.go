package runtime

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/hazure/aicp/internal/storage"
	"github.com/hazure/aicp/internal/version"
)

// ComponentLayoutSchemaVersion defines the self-describing AICP component layout schema.
const ComponentLayoutSchemaVersion = 1

// Explicit visual vs. non-visual architecture roles.
const (
	RoleNonVisualEngine     = "non_visual_engine"
	RoleNonVisualRuntime    = "non_visual_runtime"
	RoleNonVisualTranslator = "non_visual_translator"
	RoleNonVisualGraphics   = "non_visual_graphics_layer"
	RoleDisplayBridgeLayer  = "display_bridge_layer"
	RoleVisualHostUi        = "visual_host_ui_and_display"
	PackageModeUnified      = "unified_bundle"
)

// ComponentLayoutDescriptor declares AICP runtime capabilities, concrete pinned versions,
// visual vs. non-visual layer boundaries, dependency graph, hash verification rules,
// Home status & icon action rail items, and Settings controls
// so AICL remains completely decoupled from hardcoded component UI.
type ComponentLayoutDescriptor struct {
	SchemaVersion int                    `json:"schemaVersion"`
	ComponentID   string                 `json:"componentId"`
	ComponentRole string                 `json:"componentRole,omitempty"`
	PackageMode   string                 `json:"packageMode,omitempty"`
	DisplayName   string                 `json:"displayName"`
	Version       string                 `json:"version"`
	BuildNumber   string                 `json:"buildNumber"`
	Translator    string                 `json:"translator"`
	LayerBoundary *LayoutLayerBoundary   `json:"layerBoundary,omitempty"`
	LogConfig     *LayoutLogContract     `json:"logConfig,omitempty"`
	HashPolicy    LayoutHashPolicy       `json:"hashPolicy"`
	Dependencies  []LayoutDependencySpec `json:"dependencies,omitempty"`
	Components    []LayoutComponentSpec  `json:"components"`
	Home          LayoutHomeSection      `json:"home"`
	Settings      LayoutSettingsSection  `json:"settings"`
}

// LayoutLayerBoundary explicitly separates visual host UI/display concerns from non-visual runtime components.
type LayoutLayerBoundary struct {
	VisualHostRole        string   `json:"visualHostRole"`
	NonVisualCapabilities []string `json:"nonVisualCapabilities"`
}

// LayoutLogContract declares canonical container runtime log naming, reverse-index launch rotation,
// and confirms that log verbosity is driven exclusively by custom environment variables.
type LayoutLogContract struct {
	FileName      string `json:"fileName"`
	MaxBackups    int    `json:"maxBackups"`
	RotationOrder string `json:"rotationOrder"`
	EnvDrivenOnly bool   `json:"envDrivenOnly"`
}

// LayoutDependencySpec declares a concrete pinned runtime dependency required by the AICP package.
type LayoutDependencySpec struct {
	ID           string `json:"id"`
	DisplayName  string `json:"displayName"`
	Version      string `json:"version"`
	Role         string `json:"role"`
	TargetSubdir string `json:"targetSubdir,omitempty"`
	Required     bool   `json:"required"`
}

// LayoutHashPolicy instructs the host launcher how to handle launch-time hash checks.
type LayoutHashPolicy struct {
	VerifyOnLaunch    bool   `json:"verifyOnLaunch"`
	RequireLayoutFile bool   `json:"requireLayoutFile"`
	OnMismatch        string `json:"onMismatch"`
	MismatchTitle     string `json:"mismatchTitle"`
	MismatchMessage   string `json:"mismatchMessage"`
}

// LayoutComponentSpec declares a concrete pinned runtime component and optional expected file hashes.
type LayoutComponentSpec struct {
	ID                 string            `json:"id"`
	DisplayName        string            `json:"displayName"`
	Version            string            `json:"version"`
	Role               string            `json:"role,omitempty"`
	TargetSubdir       string            `json:"targetSubdir,omitempty"`
	ExpectedOutputs    []string          `json:"expectedOutputs,omitempty"`
	ExpectedFileHashes map[string]string `json:"expectedFileHashes,omitempty"`
}

// LayoutHomeSection describes Home state summary badges, guidance, and right-edge icon actions.
type LayoutHomeSection struct {
	Title        string              `json:"title"`
	Subtitle     string              `json:"subtitle"`
	StatusFields []LayoutStatusField `json:"statusFields"`
	Guidance     LayoutGuidance      `json:"guidance"`
	Actions      []LayoutActionItem  `json:"actions"`
}

// LayoutStatusField describes a status item rendered inside the Home component status card.
type LayoutStatusField struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Value string `json:"value"`
	Icon  string `json:"icon"`
}

// LayoutGuidance directs users to Download/Settings when setup is incomplete (no embedded downloader on Home).
type LayoutGuidance struct {
	IncompleteTitle   string `json:"incompleteTitle"`
	IncompleteMessage string `json:"incompleteMessage"`
	ActionID          string `json:"actionId"`
	Icon              string `json:"icon"`
}

// LayoutActionItem declares an icon-only action button rendered in the Home right action rail.
type LayoutActionItem struct {
	ID                 string `json:"id"`
	Icon               string `json:"icon"`
	ContentDescription string `json:"contentDescription"`
	VisibleWhen        string `json:"visibleWhen"` // "always", "idle", "running"
	Primary            bool   `json:"primary,omitempty"`
}

// LayoutSettingsSection describes declarative settings groups rendered under More -> Settings.
type LayoutSettingsSection struct {
	Groups []LayoutSettingGroup `json:"groups"`
}

// LayoutSettingGroup groups related toggles, choices, and triggers.
type LayoutSettingGroup struct {
	ID    string              `json:"id"`
	Title string              `json:"title"`
	Icon  string              `json:"icon"`
	Items []LayoutSettingItem `json:"items"`
}

// LayoutSettingItem declares a single toggle, choice selector, or confirmation action.
type LayoutSettingItem struct {
	Key          string   `json:"key"`
	Type         string   `json:"type"` // "toggle", "choice", "action"
	Title        string   `json:"title"`
	Description  string   `json:"description"`
	Icon         string   `json:"icon"`
	EnvKey       string   `json:"envKey,omitempty"`
	ActionID     string   `json:"actionId,omitempty"`
	DefaultValue string   `json:"defaultValue,omitempty"`
	Options      []string `json:"options,omitempty"`
}

// BuildComponentLayoutDescriptor builds the authoritative self-describing Box64 + Wine
// layout declaration using build metadata and optional deps_manifest.json (strictly rejecting "latest").
func BuildComponentLayoutDescriptor(depsManifestPath string) (ComponentLayoutDescriptor, error) {
	v := version.Current()
	ver := strings.TrimSpace(v.Version)
	if ver == "" || strings.EqualFold(ver, "latest") {
		ver = "v0.1.0g"
	}

	components := defaultLayoutComponents(ver)
	if strings.TrimSpace(depsManifestPath) != "" {
		loaded, err := loadLayoutComponentsFromManifest(depsManifestPath, ver)
		if err != nil {
			return ComponentLayoutDescriptor{}, err
		}
		if len(loaded) > 0 {
			components = loaded
		}
	}

	for _, comp := range components {
		if strings.TrimSpace(comp.Version) == "" || strings.EqualFold(strings.TrimSpace(comp.Version), "latest") {
			return ComponentLayoutDescriptor{}, fmt.Errorf("component %q declares forbidden version %q", comp.ID, comp.Version)
		}
	}

	dependencies := buildLayoutDependenciesFromComponents(components)
	for _, dep := range dependencies {
		if strings.TrimSpace(dep.Version) == "" || strings.EqualFold(strings.TrimSpace(dep.Version), "latest") {
			return ComponentLayoutDescriptor{}, fmt.Errorf("dependency %q declares forbidden version %q", dep.ID, dep.Version)
		}
	}

	statusFields := make([]LayoutStatusField, 0, len(components))
	for _, comp := range components {
		statusFields = append(statusFields, LayoutStatusField{
			Key:   comp.ID,
			Label: comp.DisplayName,
			Value: comp.Version,
			Icon:  iconForComponentID(comp.ID),
		})
	}

	return ComponentLayoutDescriptor{
		SchemaVersion: ComponentLayoutSchemaVersion,
		ComponentID:   "aicp",
		ComponentRole: RoleNonVisualEngine,
		PackageMode:   PackageModeUnified,
		DisplayName:   "AICP Box64 + Wine 兼容环境",
		Version:       ver,
		BuildNumber:   v.BuildNumber,
		Translator:    TranslatorBox64,
		LayerBoundary: &LayoutLayerBoundary{
			VisualHostRole: RoleVisualHostUi,
			NonVisualCapabilities: []string{
				"box64_translation",
				"wine_runtime",
				"component_hash_verify",
				"layout_declaration",
			},
		},
		LogConfig: &LayoutLogContract{
			FileName:      WineLogFileName,
			MaxBackups:    DefaultWineLogMaxBackups,
			RotationOrder: "reverse_index",
			EnvDrivenOnly: true,
		},
		HashPolicy: LayoutHashPolicy{
			VerifyOnLaunch:    true,
			RequireLayoutFile: true,
			OnMismatch:        "block_and_prompt_reinstall",
			MismatchTitle:     "组件哈希校验失败",
			MismatchMessage:   "检测到组件文件摘要不匹配或已损坏，已阻止启动，请在「下载」页卸载并重新安装对应组件。",
		},
		Dependencies: dependencies,
		Components:   components,
		Home: LayoutHomeSection{
			Title:        "Box64 + Wine 微 Windows 环境",
			Subtitle:     "组件自描述契约 · 独立房间沙盒隔离",
			StatusFields: statusFields,
			Guidance: LayoutGuidance{
				IncompleteTitle:   "运行环境组件未就绪",
				IncompleteMessage: "请前往「下载」页安装或补全 Wine / Box64 组件，或在「更多 -> 设置」核验配置。",
				ActionID:          "navigate_download",
				Icon:              "download",
			},
			Actions: []LayoutActionItem{
				{ID: "launch_game", Icon: "play_arrow", ContentDescription: "启动游戏", VisibleWhen: "idle", Primary: true},
				{ID: "stop_game", Icon: "stop", ContentDescription: "停止游戏", VisibleWhen: "running", Primary: true},
				{ID: "verify_components", Icon: "verified_user", ContentDescription: "校验组件", VisibleWhen: "always"},
				{ID: "navigate_download", Icon: "download", ContentDescription: "前往下载页", VisibleWhen: "always"},
			},
		},
		Settings: LayoutSettingsSection{
			Groups: []LayoutSettingGroup{
				{
					ID:    "box64_runtime",
					Title: "Box64 转译与指令优化",
					Icon:  "memory",
					Items: []LayoutSettingItem{
						{
							Key:          "box64_dynarec",
							Type:         "toggle",
							Title:        "Box64 Dynarec 动态重编译",
							Description:  "开启 ARM64 动态指令加速",
							Icon:         "speed",
							EnvKey:       "BOX64_DYNAREC",
							DefaultValue: "1",
						},
						{
							Key:          "box64_bigblock",
							Type:         "toggle",
							Title:        "大代码块合并",
							Description:  "提升连续指令块译码吞吐",
							Icon:         "tune",
							EnvKey:       "BOX64_DYNAREC_BIGBLOCK",
							DefaultValue: "1",
						},
						{
							Key:          "box64_mmap32",
							Type:         "toggle",
							Title:        "32 位低地址空间约束",
							Description:  "适配 39-bit ARM64 内核 32 位 PE 地址映射",
							Icon:         "layers",
							EnvKey:       "BOX64_MMAP32",
							DefaultValue: "1",
						},
						{
							Key:          "box64_strongmem",
							Type:         "choice",
							Title:        "内存模型严格度",
							Description:  "控制多线程同步严格度（推荐 1）",
							Icon:         "memory",
							EnvKey:       "BOX64_DYNAREC_STRONGMEM",
							DefaultValue: "1",
							Options:      []string{"0", "1", "2"},
						},
					},
				},
				{
					ID:    "wine_and_integrity",
					Title: "Wine 图形与启动校验",
					Icon:  "display_settings",
					Items: []LayoutSettingItem{
						{
							Key:          "dxvk_hud",
							Type:         "toggle",
							Title:        "DXVK HUD 帧率叠加",
							Description:  "在渲染画面显示帧率与渲染管线信息",
							Icon:         "monitor_heart",
							EnvKey:       "DXVK_HUD",
							DefaultValue: "0",
						},
						{
							Key:          "audio_driver",
							Type:         "toggle",
							Title:        "Wine 音频输出驱动",
							Description:  "启用实验性音频输出支持",
							Icon:         "volume_up",
							EnvKey:       "AICL_AUDIO_DRIVER",
							DefaultValue: "0",
						},
						{
							Key:          "verify_hashes_on_launch",
							Type:         "toggle",
							Title:        "启动前主动校验组件哈希",
							Description:  "每次启动前核验组件 SHA-256，异常时阻止启动",
							Icon:         "verified_user",
							EnvKey:       "AICR_VERIFY_HASHES",
							DefaultValue: "1",
						},
						{
							Key:         "action_verify_components",
							Type:        "action",
							Title:       "立即校验组件哈希",
							Description: "扫描已分配组件房间中的 SHA-256 清单",
							Icon:        "verified_user",
							ActionID:    "verify_components",
						},
						{
							Key:         "action_reset_prefix",
							Type:        "action",
							Title:       "重置微 Windows 前缀",
							Description: "清理并重建隔离 Wine 前缀，不删除游戏目录",
							Icon:        "restart_alt",
							ActionID:    "reset_prefix",
						},
					},
				},
			},
		},
	}, nil
}

// WriteComponentLayoutAtomic writes descriptor JSON atomically to outPath via temp file + rename.
func WriteComponentLayoutAtomic(outPath string, descriptor ComponentLayoutDescriptor) error {
	cleaned := strings.TrimSpace(outPath)
	if cleaned == "" {
		return errors.New("layout output path is required")
	}
	if dir := filepath.Dir(cleaned); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create layout output dir: %w", err)
		}
	}
	encoded, err := json.MarshalIndent(descriptor, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal layout descriptor: %w", err)
	}
	encoded = append(encoded, '\n')
	_, _, err = storage.WriteFileAtomicStream(cleaned, 0o644, func(w io.Writer) error {
		_, writeErr := io.Copy(w, bytes.NewReader(encoded))
		return writeErr
	})
	return err
}

func defaultLayoutComponents(aicpVer string) []LayoutComponentSpec {
	return []LayoutComponentSpec{
		{
			ID:          "aicp",
			DisplayName: "AICP 引擎",
			Version:     aicpVer,
			Role:        RoleNonVisualEngine,
		},
		{
			ID:              "bionic_wine",
			DisplayName:     "Wine 运行时",
			Version:         "the412-v19-proton-11.0-3-x86_64",
			Role:            RoleNonVisualRuntime,
			TargetSubdir:    "bionic_wine",
			ExpectedOutputs: []string{"bin/wine", "bin/wineserver"},
		},
		{
			ID:              "box64",
			DisplayName:     "Box64 转译器",
			Version:         "0.4.5-876ecd7-bionic",
			Role:            RoleNonVisualTranslator,
			TargetSubdir:    "box64",
			ExpectedOutputs: []string{"box64"},
			ExpectedFileHashes: map[string]string{
				"box64": "bf5fb58a899f3fc8cf5699b2308dbd17138564a04525b39a5b123438fd7b8989",
			},
		},
		{
			ID:              "dxvk",
			DisplayName:     "DXVK 图形库",
			Version:         "v3.2",
			Role:            RoleNonVisualGraphics,
			TargetSubdir:    "dxvk",
			ExpectedOutputs: []string{"d3d11.dll", "dxgi.dll", "d3d10core.dll", "d3d9.dll"},
			ExpectedFileHashes: map[string]string{
				"d3d11.dll":     "9e521b5bf5d65f1873b3163bca8002cf0c9c50ab44477e9627c5dcb6a36ab2ba",
				"dxgi.dll":      "c9d8198e15ce6415901868fc1a6ba301ffd2ceea328d2367686253895ef9836c",
				"d3d10core.dll": "a68e803f820b0df2ca92411eecce65bb3a86a4d0ba8dd3124979a70c8342989f",
				"d3d9.dll":      "d96bbb820d63b6a6eda58631136f16165776b2d2d6271da3f519825b27130b9d",
			},
		},
		{
			ID:              "dac_layer",
			DisplayName:     "Native DAC Layer",
			Version:         "r14-b4-ndk-r27c-api28",
			Role:            RoleDisplayBridgeLayer,
			TargetSubdir:    "dac_layer",
			ExpectedOutputs: []string{"libaicl_dac.so", "libVkLayer_aicl_dac.so", "VkLayer_aicl_dac.json"},
		},
	}
}

func loadLayoutComponentsFromManifest(manifestPath, aicpVer string) ([]LayoutComponentSpec, error) {
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("read deps manifest %s: %w", manifestPath, err)
	}
	var doc struct {
		Dependencies []struct {
			ID                 string            `json:"id"`
			Name               string            `json:"name"`
			Version            string            `json:"version"`
			TargetDir          string            `json:"targetDir"`
			ExpectedOutputs    []string          `json:"expectedOutputs"`
			ExpectedFileHashes map[string]string `json:"expectedFileHashes"`
		} `json:"dependencies"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse deps manifest %s: %w", manifestPath, err)
	}
	out := []LayoutComponentSpec{{
		ID:          "aicp",
		DisplayName: "AICP 引擎",
		Version:     aicpVer,
		Role:        RoleNonVisualEngine,
	}}
	for _, dep := range doc.Dependencies {
		switch dep.ID {
		case "bionic_wine", "box64", "dxvk", "dac_layer":
			out = append(out, LayoutComponentSpec{
				ID:                 dep.ID,
				DisplayName:        displayNameForComponentID(dep.ID, dep.Name),
				Version:            strings.TrimSpace(dep.Version),
				Role:               roleForComponentID(dep.ID),
				TargetSubdir:       filepath.Base(strings.TrimSpace(dep.TargetDir)),
				ExpectedOutputs:    dep.ExpectedOutputs,
				ExpectedFileHashes: dep.ExpectedFileHashes,
			})
		}
	}
	return out, nil
}

func buildLayoutDependenciesFromComponents(components []LayoutComponentSpec) []LayoutDependencySpec {
	deps := make([]LayoutDependencySpec, 0, len(components))
	for _, comp := range components {
		if comp.ID == "aicp" {
			continue
		}
		deps = append(deps, LayoutDependencySpec{
			ID:           comp.ID,
			DisplayName:  comp.DisplayName,
			Version:      comp.Version,
			Role:         roleForComponentID(comp.ID),
			TargetSubdir: comp.TargetSubdir,
			Required:     comp.ID == "bionic_wine" || comp.ID == "box64",
		})
	}
	return deps
}

func roleForComponentID(id string) string {
	switch id {
	case "aicp":
		return RoleNonVisualEngine
	case "bionic_wine":
		return RoleNonVisualRuntime
	case "box64":
		return RoleNonVisualTranslator
	case "dxvk":
		return RoleNonVisualGraphics
	case "dac_layer":
		return RoleDisplayBridgeLayer
	default:
		return RoleNonVisualRuntime
	}
}

// WriteEngineComponentBundle stages a self-describing non-visual AICP package directory
// containing `layout.json`, optional runtime binary (`libaicr.so`), and streaming `SHA256SUMS.txt`.
func WriteEngineComponentBundle(outDir, binaryPath, depsManifestPath string) (ComponentLayoutDescriptor, error) {
	cleanDir := strings.TrimSpace(outDir)
	if cleanDir == "" {
		return ComponentLayoutDescriptor{}, errors.New("engine bundle output directory is required")
	}
	if err := os.MkdirAll(cleanDir, 0o755); err != nil {
		return ComponentLayoutDescriptor{}, fmt.Errorf("create bundle dir: %w", err)
	}
	desc, err := BuildComponentLayoutDescriptor(depsManifestPath)
	if err != nil {
		return ComponentLayoutDescriptor{}, err
	}
	layoutPath := filepath.Join(cleanDir, "layout.json")
	if err := WriteComponentLayoutAtomic(layoutPath, desc); err != nil {
		return ComponentLayoutDescriptor{}, err
	}
	sumLines := make([]string, 0, 2)
	layoutSha, err := streamFileSHA256(layoutPath)
	if err != nil {
		return ComponentLayoutDescriptor{}, err
	}
	sumLines = append(sumLines, fmt.Sprintf("%s  layout.json", layoutSha))

	if cleanBin := strings.TrimSpace(binaryPath); cleanBin != "" {
		baseName := filepath.Base(cleanBin)
		destBin := filepath.Join(cleanDir, baseName)
		if _, _, err := storage.WriteFileAtomicStream(destBin, 0o755, func(w io.Writer) error {
			src, openErr := os.Open(cleanBin)
			if openErr != nil {
				return openErr
			}
			defer src.Close()
			_, copyErr := io.Copy(w, src)
			return copyErr
		}); err != nil {
			return ComponentLayoutDescriptor{}, fmt.Errorf("stage engine binary %s: %w", baseName, err)
		}
		binSha, err := streamFileSHA256(destBin)
		if err != nil {
			return ComponentLayoutDescriptor{}, err
		}
		sumLines = append(sumLines, fmt.Sprintf("%s  %s", binSha, baseName))
	}

	sumsPayload := strings.Join(sumLines, "\n") + "\n"
	if _, _, err := storage.WriteFileAtomicStream(filepath.Join(cleanDir, "SHA256SUMS.txt"), 0o644, func(w io.Writer) error {
		_, writeErr := io.Copy(w, strings.NewReader(sumsPayload))
		return writeErr
	}); err != nil {
		return ComponentLayoutDescriptor{}, fmt.Errorf("write SHA256SUMS.txt: %w", err)
	}
	return desc, nil
}

// UnifiedBundleOptions defines source directories merged into a single versioned AICP package.
type UnifiedBundleOptions struct {
	OutDir           string
	BinaryPath       string
	DepsManifestPath string
	SubdirSources    map[string]string // e.g. "bionic_wine", "box64", "dxvk", "dac_layer" -> source dir
}

// WriteUnifiedAicpBundle merges the non-visual engine binary, self-describing `layout.json`,
// and all provided runtime subdirectories under `deps/<id>/` into a single versioned bundle directory
// with a streaming `SHA256SUMS.txt` manifest.
func WriteUnifiedAicpBundle(opts UnifiedBundleOptions) (ComponentLayoutDescriptor, error) {
	cleanDir := strings.TrimSpace(opts.OutDir)
	if cleanDir == "" {
		return ComponentLayoutDescriptor{}, errors.New("unified bundle output directory is required")
	}
	desc, err := WriteEngineComponentBundle(cleanDir, opts.BinaryPath, opts.DepsManifestPath)
	if err != nil {
		return ComponentLayoutDescriptor{}, err
	}
	sumLines := make([]string, 0, 16)
	for _, rootFile := range []string{"layout.json", filepath.Base(strings.TrimSpace(opts.BinaryPath))} {
		if rootFile == "" || rootFile == "." {
			continue
		}
		full := filepath.Join(cleanDir, rootFile)
		if info, statErr := os.Stat(full); statErr == nil && !info.IsDir() {
			sha, hashErr := streamFileSHA256(full)
			if hashErr != nil {
				return ComponentLayoutDescriptor{}, hashErr
			}
			sumLines = append(sumLines, fmt.Sprintf("%s  %s", sha, rootFile))
		}
	}

	subdirOrder := []string{"bionic_wine", "box64", "dxvk", "dac_layer"}
	for _, sub := range subdirOrder {
		srcDir := strings.TrimSpace(opts.SubdirSources[sub])
		if srcDir == "" {
			continue
		}
		dstRoot := filepath.Join(cleanDir, "deps", sub)
		if err := copyDirStreaming(srcDir, dstRoot, cleanDir, &sumLines); err != nil {
			return ComponentLayoutDescriptor{}, fmt.Errorf("stage unified dep %s: %w", sub, err)
		}
	}

	sumsPayload := strings.Join(sumLines, "\n") + "\n"
	if _, _, err := storage.WriteFileAtomicStream(filepath.Join(cleanDir, "SHA256SUMS.txt"), 0o644, func(w io.Writer) error {
		_, writeErr := io.Copy(w, strings.NewReader(sumsPayload))
		return writeErr
	}); err != nil {
		return ComponentLayoutDescriptor{}, fmt.Errorf("write unified SHA256SUMS.txt: %w", err)
	}
	return desc, nil
}

func copyDirStreaming(srcRoot, dstRoot, bundleRoot string, sumLines *[]string) error {
	return filepath.Walk(srcRoot, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcRoot, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dstRoot, 0o755)
		}
		target := filepath.Join(dstRoot, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		perm := info.Mode().Perm()
		if perm == 0 {
			perm = 0o644
		}
		if _, _, err := storage.WriteFileAtomicStream(target, perm, func(w io.Writer) error {
			src, openErr := os.Open(path)
			if openErr != nil {
				return openErr
			}
			defer src.Close()
			_, copyErr := io.Copy(w, src)
			return copyErr
		}); err != nil {
			return err
		}
		sha, err := streamFileSHA256(target)
		if err != nil {
			return err
		}
		bundleRel, err := filepath.Rel(bundleRoot, target)
		if err != nil {
			return err
		}
		*sumLines = append(*sumLines, fmt.Sprintf("%s  %s", sha, filepath.ToSlash(bundleRel)))
		return nil
	})
}

func displayNameForComponentID(id, fallback string) string {
	switch id {
	case "bionic_wine":
		return "Wine 运行时"
	case "box64":
		return "Box64 转译器"
	case "dxvk":
		return "DXVK 图形库"
	case "dac_layer":
		return "Native DAC Layer"
	default:
		return fallback
	}
}

func iconForComponentID(id string) string {
	switch id {
	case "aicp":
		return "extension"
	case "bionic_wine":
		return "terminal"
	case "box64":
		return "memory"
	case "dxvk":
		return "layers"
	case "dac_layer":
		return "display_settings"
	default:
		return "info"
	}
}

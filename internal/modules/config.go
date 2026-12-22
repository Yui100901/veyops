package modules

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"
)

// InstallationFile is the default manifest under DATA_DIR. External
// installation files are managed by the deployer.
const InstallationFile = "modules.json"

const configLimit = 64 << 10

func Path() string {
	if f := os.Getenv("VEYOPS_MODULE_FILE"); f != "" {
		return f
	}
	root := os.Getenv("DATA_DIR")
	if root == "" {
		root = "data"
	}
	return filepath.Join(root, InstallationFile)
}

func Configured() bool {
	return os.Getenv("VEYOPS_MODULES") != "" || os.Getenv("VEYOPS_PRESET") != "" || os.Getenv("VEYOPS_MODULE_FILE") != ""
}

// Reject duplicate, unknown or incorrectly capitalised keys. In particular an
// invalid enable list must never be interpreted as a request for all modules.
func ReadInstallation(r io.Reader) (Installation, error) {
	var spec Installation
	data, err := io.ReadAll(io.LimitReader(r, configLimit+1))
	if err != nil {
		return spec, err
	}
	if len(data) > configLimit || !utf8.Valid(data) {
		return spec, errors.New("安装清单需要 UTF-8，最大 64 KiB")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return spec, errors.New("需要 JSON 对象格式的模块清单")
	}
	fields := map[string]any{"version": &spec.Version, "preset": &spec.Preset, "install": &spec.Install, "enable": &spec.Enable, "exclude": &spec.Exclude}
	for d.More() {
		k, e := d.Token()
		key, _ := k.(string)
		dest, ok := fields[key]
		if e != nil || !ok {
			return spec, fmt.Errorf("不支持或重复的模块清单字段 %q", key)
		}
		delete(fields, key)
		if err = d.Decode(dest); err != nil {
			return spec, fmt.Errorf("请核对模块清单字段 %s 的类型", key)
		}
	}
	if _, err = d.Token(); err != nil || len(fields) > 0 {
		return spec, errors.New("模块清单不完整，需要 version、preset、install、enable、exclude")
	}
	if _, err = d.Token(); err != io.EOF {
		return spec, errors.New("模块清单含多余内容")
	}
	return spec, nil
}

func loadFile(path string) (Installation, error) {
	var s Installation
	fi, err := os.Lstat(path)
	if err != nil {
		return s, err
	}
	if !fi.Mode().IsRegular() {
		return s, fmt.Errorf("模块清单应为普通文件 %s", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return s, err
	}
	defer f.Close()
	return ReadInstallation(f)
}

func Load() (Installation, *Plan, error) {
	path := Path()
	s, err := loadFile(path)
	name, exact := os.Getenv("VEYOPS_PRESET"), os.Getenv("VEYOPS_MODULES")
	if err == nil {
		if name != "" || exact != "" {
			return s, nil, fmt.Errorf("%s 已存在，请清除 VEYOPS_PRESET 和 VEYOPS_MODULES，避免覆盖已安装模块", path)
		}
		p, e := s.Resolve()
		return s, p, e
	}
	if !errors.Is(err, os.ErrNotExist) || os.Getenv("VEYOPS_MODULE_FILE") != "" {
		return s, nil, fmt.Errorf("无法加载 %s，启动前请修复安装清单: %w", path, err)
	}
	if exact != "" {
		if name != "" {
			return s, nil, errors.New("冲突的 VEYOPS_PRESET 和 VEYOPS_MODULES，请只保留一项")
		}
		p, e := Resolve(exact)
		if e != nil {
			return s, nil, e
		}
		return Installation{Schema, "custom", p.Names(), p.Names(), []string{}}, p, nil
	}
	if name == "" {
		name = "full"
	}
	s, err = NewInstallation(name)
	if err != nil {
		return s, nil, err
	}
	p, err := s.Resolve()
	return s, p, err
}

func LoadPlan() (*Plan, error) {
	_, p, err := Load()
	return p, err
}

// Materialise once with an atomic no-replace link. Re-running installation
// reads the current file (including local edits), even after a version change.
func Install(path string, s Installation) (Installation, bool, error) {
	if _, err := s.Resolve(); err != nil {
		return s, false, err
	}
	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0700); err != nil {
		return s, false, err
	}
	f, err := os.CreateTemp(parent, ".modules-*.json")
	if err != nil {
		return s, false, err
	}
	defer os.Remove(f.Name())
	enc := json.NewEncoder(f)
	enc.SetIndent("", "  ")
	if err = enc.Encode(s); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return s, false, err
	}
	if err = os.Link(f.Name(), path); errors.Is(err, os.ErrExist) {
		current, e := loadFile(path)
		if e == nil {
			_, e = current.Resolve()
		}
		return current, false, e
	}
	return s, err == nil, err
}

func Choices(preset, install, add, exclude, enable string) (Installation, error) {
	var s Installation
	list := func(v string) []string {
		if v == "" {
			return []string{}
		}
		parts := strings.Split(v, ",")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}
		return parts
	}
	if install != "" {
		if preset != "" {
			return s, errors.New("请使用 --preset 或 --install 之一")
		}
		s = Installation{Version: Schema, Preset: "custom", Install: list(install)}
	} else {
		if preset == "" {
			preset = "full"
		}
		var err error
		s, err = NewInstallation(preset)
		if err != nil {
			return s, err
		}
	}
	s.Exclude = list(exclude)
	s.Install = append(difference(s.Install, s.Exclude), list(add)...)
	s.Enable = slices.Clone(s.Install)
	if enable != "" {
		s.Enable = list(enable)
	}
	_, err := s.Resolve()
	return s, err
}

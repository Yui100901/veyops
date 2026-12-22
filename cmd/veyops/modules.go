package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/Yui100901/veyops/internal/modules"
)

func moduleCommand(args []string, w io.Writer) error {
	usage := errors.New("usage: veyops modules presets|check|plan|install [--preset NAME | --install LIST] [--add LIST] [--exclude LIST] [--enable LIST]")
	if len(args) == 0 {
		return usage
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	switch args[0] {
	case "presets":
		if len(args) != 1 {
			return usage
		}
		return enc.Encode(modules.Presets())
	case "check":
		if len(args) != 1 {
			return usage
		}
		spec, p, err := modules.Load()
		if err != nil {
			return err
		}
		return enc.Encode(spec.Summary(p))
	case "install", "plan":
	default:
		return usage
	}
	f := flag.NewFlagSet("modules "+args[0], flag.ContinueOnError)
	f.SetOutput(io.Discard)
	preset := f.String("preset", "", "模板名称")
	install := f.String("install", "", "自定义安装目标")
	add := f.String("add", "", "追加模块")
	exclude := f.String("exclude", "", "排除模块")
	enable := f.String("enable", "", "只启用指定模块及其必需依赖")
	if err := f.Parse(args[1:]); err != nil {
		return fmt.Errorf("%w: %v", usage, err)
	}
	if f.NArg() != 0 {
		return usage
	}
	var empty bool
	f.Visit(func(v *flag.Flag) {
		if v.Value.String() == "" {
			empty = true
		}
	})
	if empty {
		return usage
	}
	s, err := modules.Choices(*preset, *install, *add, *exclude, *enable)
	if err != nil {
		return err
	}
	target, err := s.Resolve()
	if err != nil {
		return err
	}
	path := modules.Path()
	if args[0] == "plan" {
		_, p, e := modules.Load()
		if e != nil {
			if !errors.Is(e, os.ErrNotExist) {
				return e
			}
			p, e = modules.Resolve("core,access")
			if e != nil {
				return e
			}
		}
		return enc.Encode(struct {
			modules.Summary
			Changes modules.Diff `json:"changes"`
		}{s.Summary(target), modules.Changes(p, target)})
	}
	if os.Getenv("VEYOPS_PRESET") != "" || os.Getenv("VEYOPS_MODULES") != "" {
		return errors.New("安装文件前请移除 VEYOPS_PRESET 和 VEYOPS_MODULES，改用 --preset 或 --install")
	}
	current, created, err := modules.Install(path, s)
	if err != nil {
		return err
	}
	actual, err := current.Resolve()
	if err != nil {
		return err
	}
	return enc.Encode(struct {
		modules.Summary
		Path    string       `json:"path"`
		Created bool         `json:"created"`
		Pending modules.Diff `json:"notApplied"`
	}{current.Summary(actual), path, created, modules.Changes(actual, target)})
}

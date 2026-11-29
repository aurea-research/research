package config

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
)

func Parse(fs *flag.FlagSet, args []string, configFile *string) error {
	for i, arg := range args {
		if arg == "--config" || arg == "-config" {
			if i+1 >= len(args) {
				return errors.New("missing configuration path")
			}
			*configFile = args[i+1]
		}
		if raw, ok := strings.CutPrefix(arg, "--config="); ok {
			*configFile = raw
		}
		if raw, ok := strings.CutPrefix(arg, "-config="); ok {
			*configFile = raw
		}
		if arg == "--help" || arg == "-h" || arg == "-help" {
			return fs.Parse(args)
		}
	}
	if *configFile != "" {
		if err := load(fs, *configFile); err != nil {
			return err
		}
	}
	var invalid error
	fs.VisitAll(func(f *flag.Flag) {
		key := "PIPELINE_" + strings.ToUpper(strings.ReplaceAll(f.Name, "-", "_"))
		if f.Name == "config" {
			return
		}
		if value, ok := os.LookupEnv(key); ok {
			if err := fs.Set(f.Name, value); err != nil {
				invalid = fmt.Errorf("invalid variable %s", key)
			}
		}
	})
	if invalid != nil {
		return invalid
	}
	return fs.Parse(args)
}

func load(fs *flag.FlagSet, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	seen := map[string]bool{}
	s := bufio.NewScanner(f)
	for n := 1; s.Scan(); n++ {
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		name := strings.ReplaceAll(key, "_", "-")
		if !ok || seen[name] || name == "config" || fs.Lookup(name) == nil {
			return fmt.Errorf("unknown or duplicate TOML option at line %d", n)
		}
		seen[name] = true
		value = strings.TrimSpace(value)
		if strings.HasPrefix(value, `"`) {
			end := 1
			for end < len(value) {
				if value[end] == '\\' {
					end += 2
					continue
				}
				if value[end] == '"' {
					break
				}
				end++
			}
			if end >= len(value) {
				return fmt.Errorf("unterminated TOML string at line %d", n)
			}
			tail := strings.TrimSpace(value[end+1:])
			if tail != "" && !strings.HasPrefix(tail, "#") {
				return fmt.Errorf("invalid trailing TOML content at line %d", n)
			}
			var decoded string
			if json.Unmarshal([]byte(value[:end+1]), &decoded) != nil {
				return fmt.Errorf("invalid TOML string at line %d", n)
			}
			value = decoded
		} else {
			raw, _, _ := strings.Cut(value, "#")
			value = strings.TrimSpace(raw)
		}
		if err = fs.Set(name, value); err != nil {
			return fmt.Errorf("invalid TOML value at line %d", n)
		}
	}
	return s.Err()
}

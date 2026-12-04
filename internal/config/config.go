// Package config loads validated settings from the environment.
package config

import (
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"strings"

	"github.com/caarlos0/env/v11"
)

const fileSuffix = "_FILE"

// Common holds the settings every binary needs.
type Common struct {
	Env         string   `env:"APP_ENV" envDefault:"dev"`
	LogLevel    LogLevel `env:"LOG_LEVEL" envDefault:"info"`
	OpsAddr     string   `env:"OPS_ADDR" envDefault:":9090"`
	DatabaseURL string   `env:"DATABASE_URL,required,notEmpty"`
}

// LogLevel is a slog level parsed from LOG_LEVEL; it is a slog.Leveler.
type LogLevel slog.Level

func (l *LogLevel) UnmarshalText(b []byte) error {
	var v slog.Level
	if err := v.UnmarshalText(b); err != nil {
		return fmt.Errorf("LOG_LEVEL: %w", err)
	}
	*l = LogLevel(v)
	return nil
}

func (l LogLevel) Level() slog.Level { return slog.Level(l) }

// Base lets any config embedding Common be handed to code that only needs Common.
func (c *Common) Base() *Common { return c }

// API adds the settings only the api binary needs.
type API struct {
	Common
	HTTPAddr string `env:"HTTP_ADDR" envDefault:":8080"`
}

// Load fills cfg (a pointer to a struct) from the environment. For each
// variable the struct declares, NAME_FILE names a file whose content is used
// as NAME (Docker secrets). Errors name the offending variable.
func Load(cfg any) error {
	environ, err := withFileVars(os.Environ(), declaredNames(reflect.TypeOf(cfg)))
	if err != nil {
		return err
	}
	return env.ParseWithOptions(cfg, env.Options{Environment: environ})
}

// declaredNames lists the env variable names in t's `env` tags, including nested structs.
func declaredNames(t reflect.Type) []string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	var names []string
	for f := range t.Fields() {
		if tag, ok := f.Tag.Lookup("env"); ok {
			if name, _, _ := strings.Cut(tag, ","); name != "" {
				names = append(names, name)
			}
		}
		names = append(names, declaredNames(f.Type)...)
	}
	return names
}

func withFileVars(environ []string, names []string) (map[string]string, error) {
	vars := make(map[string]string, len(environ))
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			vars[k] = v
		}
	}
	for _, name := range names {
		path := vars[name+fileSuffix]
		if path == "" || vars[name] != "" {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("config: %s%s: %w", name, fileSuffix, err)
		}
		vars[name] = strings.TrimSpace(string(b))
	}
	return vars, nil
}

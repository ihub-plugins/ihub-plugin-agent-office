package main

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"

	kit "ihub-plugin-agent-office/kit"
)

//go:embed locales/zh-CN.json
var zhRaw []byte

//go:embed locales/en.json
var enRaw []byte

//go:embed hero.html
var heroHTML string

var catZH map[string]string
var catEN map[string]string

func init() {
	_ = json.Unmarshal(zhRaw, &catZH)
	_ = json.Unmarshal(enRaw, &catEN)
}

func tr(locale, key string, vars map[string]any) string {
	s := ""
	if kit.IsZh(locale) {
		s = catZH[key]
	}
	if s == "" {
		s = catEN[key]
	}
	if s == "" {
		s = key
	}
	for k, v := range vars {
		s = strings.ReplaceAll(s, "{"+k+"}", fmt.Sprint(v))
	}
	return s
}

// clipPlain matches host plugin_api.clip: no whitespace collapsing, limit-1 + ellipsis.
func clipPlain(s string, limit int) string {
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	if limit <= 0 {
		return ""
	}
	return string(r[:limit-1]) + "…"
}

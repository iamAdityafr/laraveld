package watch

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

const (
	rootRel       = "."
	suffixPattern = "*"
)

var errNoInclude = errors.New("watch: no include paths")

type rules struct {
	include       []string
	excludePrefix []string
	excludeSuffix []string
}

func parseRules(include, exclude []string) (rules, error) {
	if len(include) == 0 {
		return rules{}, errNoInclude
	}

	parsed := rules{
		include:       make([]string, 0, len(include)),
		excludePrefix: make([]string, 0, len(exclude)),
		excludeSuffix: make([]string, 0, len(exclude)),
	}

	for _, p := range include {
		rel, err := parseRelative(p)
		if err != nil {
			return rules{}, fmt.Errorf("watch: include %q: %w", p, err)
		}

		parsed.include = append(parsed.include, rel)
	}

	for _, p := range exclude {
		if suffix, ok := strings.CutPrefix(p, suffixPattern); ok {
			if suffix == "" || strings.Contains(suffix, "/") {
				return rules{}, fmt.Errorf(
					"watch: exclude %q: a suffix pattern is %q followed by a file name ending",
					p,
					suffixPattern,
				)
			}

			parsed.excludeSuffix = append(parsed.excludeSuffix, suffix)

			continue
		}

		rel, err := parseRelative(p)
		if err != nil {
			return rules{}, fmt.Errorf("watch: exclude %q: %w", p, err)
		}

		parsed.excludePrefix = append(parsed.excludePrefix, rel)
	}

	return parsed, nil
}

func parseRelative(p string) (string, error) {
	if p == "" {
		return "", errors.New("empty path")
	}

	if filepath.IsAbs(p) {
		return "", errors.New("must be relative to the root")
	}

	rel := path.Clean(filepath.ToSlash(p))
	if rel == rootRel || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", errors.New("must name a path under the root")
	}

	return rel, nil
}

func within(rel, prefix string) bool {
	return rel == prefix || strings.HasPrefix(rel, prefix+"/")
}

func (r rules) included(rel string) bool {
	for _, inc := range r.include {
		if within(rel, inc) {
			return true
		}
	}

	return false
}

func (r rules) leadsToInclude(rel string) bool {
	if rel == rootRel {
		return true
	}

	for _, inc := range r.include {
		if strings.HasPrefix(inc, rel+"/") {
			return true
		}
	}

	return false
}

func (r rules) excluded(rel string) bool {
	for _, prefix := range r.excludePrefix {
		if within(rel, prefix) {
			return true
		}
	}

	for _, suffix := range r.excludeSuffix {
		if strings.HasSuffix(rel, suffix) {
			return true
		}
	}

	return false
}

func (r rules) reported(rel string) bool {
	return r.included(rel) && !r.excluded(rel)
}

func (r rules) watchedDir(rel string) bool {
	return !r.excluded(rel) && (r.included(rel) || r.leadsToInclude(rel))
}

package app

import (
	"context"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stubbedev/laraveld/internal/laravel"
)

// modelSummary is the list-mode row: lightweight so a large app doesn't flood
// the context.
type modelSummary struct {
	Name      string `json:"name"`
	Class     string `json:"class"`
	Table     string `json:"table,omitempty"`
	File      string `json:"file"`
	Factory   string `json:"factory,omitempty"`
	Relations int    `json:"relations"`
	Partial   bool   `json:"partial,omitempty"`
}

// modelsResultKey is the list-mode result key holding the summaries.
const modelsResultKey = "models"

func models(ctx context.Context, req *mcp.CallToolRequest, args map[string]any) (toolResult, error) {
	proj, err := resolveProject(ctx, req, liveEnv)
	if err != nil {
		return toolResult{}, err
	}

	found := proj.Models()
	if len(found) == 0 {
		return textResult("No Eloquent models found under app/, Modules/, or src/."), nil
	}

	slices.SortFunc(found, func(a, b laravel.Model) int { return strings.Compare(a.Class, b.Class) })

	// Detail mode: a name/class filter returns full info for matches.
	if query := argString(args, "model"); query != "" {
		matches := matchModels(found, query)
		if len(matches) == 0 {
			return textResult("No model matching " + query), nil
		}

		return jsonResult(ctx, matches), nil
	}

	out := summarizeModels(found)

	return jsonResult(ctx, map[string]any{
		"count":         len(out),
		modelsResultKey: out,
		keyNote:         "Pass `model` (name or class substring) for full columns/casts/relations.",
	}), nil
}

// matchModels returns the models whose name matches query (exactly or
// case-insensitively) or whose class contains it.
func matchModels(found []laravel.Model, query string) []laravel.Model {
	var matches []laravel.Model

	for _, info := range found {
		if info.Name == query || strings.EqualFold(info.Name, query) || strings.Contains(info.Class, query) {
			matches = append(matches, info)
		}
	}

	return matches
}

func summarizeModels(found []laravel.Model) []modelSummary {
	out := make([]modelSummary, 0, len(found))
	for _, info := range found {
		out = append(out, modelSummary{
			Name:      info.Name,
			Class:     info.Class,
			Table:     info.Table,
			File:      info.File,
			Factory:   info.Factory,
			Relations: len(info.Relations),
			Partial:   info.Partial,
		})
	}

	return out
}

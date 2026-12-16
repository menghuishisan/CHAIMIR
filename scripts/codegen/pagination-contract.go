// From backend/: go run ../scripts/codegen/pagination-contract.go [--check]
package main

import (
	"bytes"
	"flag"
	"fmt"
	"go/format"
	"math"
	"os"

	"sigs.k8s.io/yaml"
)

type parameter struct {
	Name     string `json:"name"`
	In       string `json:"in"`
	Required bool   `json:"required"`
	Schema   struct {
		Type    string `json:"type"`
		Default int    `json:"default"`
		Minimum int    `json:"minimum"`
		Maximum *int   `json:"maximum"`
	} `json:"schema"`
}

func (p parameter) positiveQuery(name string) bool {
	return p.Name == name && p.In == "query" && !p.Required && p.Schema.Type == "integer" &&
		p.Schema.Minimum == 1 && p.Schema.Default >= p.Schema.Minimum
}

func main() {
	check := flag.Bool("check", false, "verify generated files without writing")
	flag.Parse()
	if err := generate(*check); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func generate(check bool) error {
	const source = "api/openapi.yaml"
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	var openAPI struct {
		Components struct {
			Parameters struct {
				PageQuery parameter `json:"PageQuery"`
				SizeQuery parameter `json:"SizeQuery"`
			} `json:"parameters"`
		} `json:"components"`
	}
	if err := yaml.Unmarshal(data, &openAPI); err != nil {
		return fmt.Errorf("%s: %w", source, err)
	}
	page, size := openAPI.Components.Parameters.PageQuery, openAPI.Components.Parameters.SizeQuery
	max := size.Schema.Maximum
	if !page.positiveQuery("page") || page.Schema.Maximum != nil || !size.positiveQuery("size") ||
		max == nil || *max < size.Schema.Default || *max > math.MaxInt32 || page.Schema.Default > math.MaxInt32 / *max {
		return fmt.Errorf("%s: invalid PageQuery or SizeQuery for int32 SQL pagination", source)
	}

	const header = "// Code generated from backend/api/openapi.yaml by scripts/codegen/pagination-contract.go; DO NOT EDIT.\n"
	goSource, err := format.Source(fmt.Appendf(nil, header+`
package pagex

const (
	defaultPage = %d
	defaultSize = %d
	// MaxSize is the single-page limit declared by the API.
	MaxSize = %d
)
`, page.Schema.Default, size.Schema.Default, *max))
	if err != nil {
		return err
	}
	tsSource := fmt.Appendf(nil, header+`export const PAGINATION_DEFAULT_SIZE = %d
export const PAGINATION_MAX_SIZE = %d
`, size.Schema.Default, *max)
	for _, output := range []struct {
		path string
		data []byte
	}{
		{"internal/platform/pagex/contract_generated.go", goSource},
		{"../frontend/packages/api-client/src/constants/pagination.ts", tsSource},
	} {
		if check {
			actual, err := os.ReadFile(output.path)
			if err != nil || !bytes.Equal(actual, output.data) {
				return fmt.Errorf("%s differs from %s; run go run ../scripts/codegen/pagination-contract.go from backend/", output.path, source)
			}
		} else if err := os.WriteFile(output.path, output.data, 0o644); err != nil {
			return err
		}
	}
	if check {
		fmt.Println("Pagination outputs match OpenAPI.")
	}
	return nil
}

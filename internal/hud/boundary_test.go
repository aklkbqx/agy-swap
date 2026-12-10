package hud_test

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHUDPackageSecurityAndDependencyBoundary(t *testing.T) {
	packages := []string{
		".",
		filepath.Join("..", "hudstudio"),
		filepath.Join("..", "hudcli"),
		filepath.Join("..", "hudipc"),
	}
	forbiddenSubstrings := []string{
		"internal/app",
		"internal/daemon",
		"internal/client",
		"internal/demoserver",
		"internal/store",
	}

	fset := token.NewFileSet()
	for _, pkgDir := range packages {
		entries, err := os.ReadDir(pkgDir)
		if err != nil {
			t.Fatalf("read dir %s: %v", pkgDir, err)
		}
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".go") || strings.HasSuffix(ent.Name(), "_test.go") {
				continue
			}
			fullPath := filepath.Join(pkgDir, ent.Name())
			file, err := parser.ParseFile(fset, fullPath, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse %s: %v", fullPath, err)
			}
			for _, imp := range file.Imports {
				p := strings.Trim(imp.Path.Value, `"`)
				for _, bad := range forbiddenSubstrings {
					if strings.Contains(p, bad) {
						t.Fatalf("security boundary violation: %s imports forbidden package %q", fullPath, p)
					}
				}
				firstSeg := p
				if slash := strings.IndexByte(p, '/'); slash >= 0 {
					firstSeg = p[:slash]
				}
				if strings.Contains(firstSeg, ".") && !strings.HasPrefix(p, "github.com/aklkbqx/agy-swap/v3/internal/hud") {
					t.Fatalf("zero-dep boundary violation: %s imports external package %q", fullPath, p)
				}
			}
		}
	}
}

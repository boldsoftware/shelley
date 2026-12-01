package browse

import (
	"strings"

	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/js"
)

// Classify the input, not the value it returns: a handler reference must not run.
func callLiteral(source string) string {
	s := strings.TrimSpace(source)
	if !(strings.HasPrefix(s, "(") || strings.HasPrefix(s, "async") || strings.HasPrefix(s, "function") || strings.HasPrefix(s, "/")) {
		return source
	}
	group := "(" + strings.TrimSuffix(s, ";") + "\n)"
	tree, err := js.Parse(parse.NewInputString(group), js.Options{})
	if err != nil || len(tree.List) != 1 {
		return source
	}
	stmt, ok := tree.List[0].(*js.ExprStmt)
	if !ok {
		return source
	}
	expr := stmt.Value
	depth := 0
	for {
		g, ok := expr.(*js.GroupExpr)
		if !ok {
			break
		}
		depth++
		expr = g.X
	}
	var params js.Params
	switch f := expr.(type) {
	case *js.ArrowFunc:
		params = f.Params
	case *js.FuncDecl:
		if f.Generator || (f.Name != nil && depth < 2) {
			return source // Leave a named declaration alone unless explicitly grouped.
		}
		params = f.Params
	default:
		return source
	}
	if len(params.List) != 0 || params.Rest != nil {
		return source
	}
	return group + "()"
}

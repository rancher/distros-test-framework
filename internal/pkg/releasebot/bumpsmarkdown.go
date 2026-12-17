package releasebot

import (
	"html"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

// Markers in a rendered body: unresolvedRef, a reference shown only as code (GitHub does not link it);
// opaqueLink, content that cannot name a parent; deletedRef, a struck-through reference.
const (
	unresolvedRef = "\uE000"
	opaqueLink    = "\uE001"
	deletedRef    = "\uE002"
)

var (
	// GitHub Flavored Markdown links bare URLs, as GitHub does.
	bodyMarkdown = goldmark.New(goldmark.WithExtensions(extension.GFM))
	codeRef      = regexp.MustCompile(`(?i)^\s*` + parentToken + `\S*\s*$`)
	htmlComment  = regexp.MustCompile(`(?s)<!--.*?-->`)
	htmlAnchor   = regexp.MustCompile(`(?i)<a\s`)
)

// renderedRefs is a backport body as GitHub shows it, for the reference rules: a link gives way to its
// GitHub destination or opaqueLink, a reference alone in code to unresolvedRef; code examples and HTML
// comments drop out.
func renderedRefs(body string) (string, error) {
	src := []byte(body)
	pc := parser.NewContext()
	doc := bodyMarkdown.Parser().Parse(text.NewReader(src), parser.WithContext(pc))

	// shortcut: reference-style links go to a person. Resolve their definitions if backport bodies use them.
	if len(pc.References()) > 0 {
		return "", errAmbiguousParent
	}

	var shown strings.Builder
	walkErr := ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			return renderNode(&shown, n, src)
		}
		if n.Type() == ast.TypeBlock {
			shown.WriteString("\n")
		}

		return ast.WalkContinue, nil
	})
	if walkErr != nil {
		return "", walkErr
	}

	// Link syntax shown as text (escaped brackets) sits next to a reference it may hide.
	if strings.Contains(shown.String(), "](") {
		return "", errAmbiguousParent
	}

	return shown.String(), nil
}

func renderNode(shown *strings.Builder, n ast.Node, src []byte) (ast.WalkStatus, error) {
	switch node := n.(type) {
	case *ast.List:
		// A parent phrase that introduces several items needs review. Descriptions
		// between their issue numbers can hide all but the first from the grammar.
		if node.ChildCount() > 1 {
			shown.WriteString(" " + opaqueLink + " ")
		}
	case *extast.Strikethrough:
		shown.WriteString(" " + deletionMarker(node, src) + " ")

		return ast.WalkSkipChildren, nil
	case *ast.Text:
		shown.WriteString(html.UnescapeString(string(node.Segment.Value(src))))
		if node.SoftLineBreak() || node.HardLineBreak() {
			shown.WriteString("\n")
		}
	case *ast.String:
		shown.WriteString(string(node.Value))
	case *ast.CodeSpan, *ast.CodeBlock, *ast.FencedCodeBlock:
		code := nodeText(n, src)
		if codeRef.Match(code) {
			shown.WriteString(" " + unresolvedRef + " ")
		} else if n.Kind() == ast.KindCodeSpan && explicitParent.Match(code) {
			// A span like "issue #10" is unsafe as a target but can be an unrelated example.
			shown.WriteString(" " + opaqueLink + " ")
		}

		return ast.WalkSkipChildren, nil
	case *ast.RawHTML, *ast.HTMLBlock:
		return renderHTML(shown, n, src)
	case *ast.AutoLink:
		shown.WriteString(" " + linkTarget(string(node.URL(src))) + " ")

		return ast.WalkSkipChildren, nil
	case *ast.Link:
		return renderLink(shown, node, src)
	case *ast.Image:
		shown.WriteString(" " + opaqueLink + " ")

		return ast.WalkSkipChildren, nil
	}

	return ast.WalkContinue, nil
}

// deletionMarker preserves the fact that a reference was removed, without making it a candidate.
// Read the same text and link destinations as the main walk, even inside emphasis.
func deletionMarker(node ast.Node, src []byte) string {
	var deleted strings.Builder
	walkErr := ast.Walk(node, func(child ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering || child.Kind() == extast.KindStrikethrough {
			return ast.WalkContinue, nil
		}

		return renderNode(&deleted, child, src)
	})
	body := deleted.String()
	if walkErr != nil || strings.Contains(body, unresolvedRef) || explicitParent.MatchString(body) {
		return deletedRef
	}

	return opaqueLink
}

// A link's label may say it is the backport ("Backport #30"), never which issue: the destination does.
// A label naming one next to a destination the bot cannot check needs a person.
func renderLink(shown *strings.Builder, link *ast.Link, src []byte) (ast.WalkStatus, error) {
	label := string(nodeText(link, src))
	target := linkTarget(string(link.Destination))
	explicit := backportLabel.MatchString(label)
	if target == opaqueLink && (explicit || parentRef.MatchString(label)) {
		return ast.WalkStop, errAmbiguousParent
	}

	if explicit {
		shown.WriteString(" Backport")
	}
	shown.WriteString(" " + target + " ")

	return ast.WalkSkipChildren, nil
}

// GitHub hides comments and renders other HTML. An anchor's text hides its destination, and a
// reference elsewhere in HTML cannot be checked.
func renderHTML(shown *strings.Builder, n ast.Node, src []byte) (ast.WalkStatus, error) {
	markup := htmlComment.ReplaceAll(nodeText(n, src), nil)
	if htmlAnchor.Match(markup) {
		return ast.WalkStop, errAmbiguousParent
	}
	if explicitParent.Match(markup) {
		shown.WriteString(" " + unresolvedRef + " ")
	}

	return ast.WalkSkipChildren, nil
}

// linkTarget is the GitHub issue or pull request a link points to, a root-relative path resolved as
// GitHub does, else opaqueLink.
func linkTarget(destination string) string {
	if strings.HasPrefix(destination, "/") && !strings.HasPrefix(destination, "//") {
		destination = "https://github.com" + destination
	}
	if url := parentURL.FindString(destination); url != "" {
		return url
	}

	return opaqueLink
}

// nodeText is the source text of n: a block's lines, raw HTML, or an inline node's text.
func nodeText(n ast.Node, src []byte) []byte {
	var out []byte
	appendLines := func(lines *text.Segments) {
		for i := range lines.Len() {
			segment := lines.At(i)
			out = append(out, segment.Value(src)...)
		}
	}

	switch node := n.(type) {
	case *ast.RawHTML:
		appendLines(node.Segments)

		return out
	case *ast.HTMLBlock:
		appendLines(node.Lines())
		if node.HasClosure() {
			out = append(out, node.ClosureLine.Value(src)...)
		}

		return out
	}
	if n.Type() == ast.TypeBlock {
		appendLines(n.Lines())

		return out
	}

	_ = ast.Walk(n, func(c ast.Node, entering bool) (ast.WalkStatus, error) {
		switch c := c.(type) {
		case *ast.Text:
			if entering {
				out = append(out, c.Segment.Value(src)...)
				if c.SoftLineBreak() {
					out = append(out, ' ')
				}
			}
		case *ast.String:
			if entering {
				out = append(out, c.Value...)
			}
		}

		return ast.WalkContinue, nil
	})

	return out
}

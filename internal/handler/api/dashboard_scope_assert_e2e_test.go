//go:build e2e

package api_test

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

func assertDashboardRows(
	t *testing.T,
	document *html.Node,
	wanted map[string]map[int64]string,
) {
	t.Helper()
	empty := true
	for _, expected := range wanted {
		if len(expected) > 0 {
			empty = false
			break
		}
	}
	if empty {
		// Visibility for nothing renders the all-clear card instead of the
		// attention/running sections.
		sections := dashboardElements(document, "id", "home-deployments")
		if len(sections) != 1 {
			t.Fatal("expected one dashboard panel")
		}
		if !strings.Contains(
			dashboardText(sections[0]),
			"All clear",
		) || strings.Contains(dashboardText(sections[0]), "/deployments/") {
			t.Fatalf("empty dashboard shows rows or lost the all-clear summary")
		}
		return
	}
	for sectionID, expected := range wanted {
		verifyDashboardSection(t, document, sectionID, expected)
	}
}

func verifyDashboardSection(
	t *testing.T,
	document *html.Node,
	sectionID string,
	expected map[int64]string,
) {
	t.Helper()
	sections := dashboardElements(document, "id", sectionID)
	if len(sections) != 1 {
		t.Fatalf("expected one section %s", sectionID)
	}
	actual := make(map[int64]string)
	for _, node := range dashboardElements(sections[0], "href", "") {
		for _, attr := range node.Attr {
			if attr.Key != "href" {
				continue
			}
			rest, hasProject := strings.CutPrefix(attr.Val, "/projects/")
			projectPart, idPart, hasDeployment := strings.Cut(
				rest,
				"/deployments/",
			)
			projectID, perr := strconv.ParseInt(projectPart, 10, 64)
			id, err := strconv.ParseInt(idPart, 10, 64)
			if !hasProject || !hasDeployment || perr != nil || err != nil ||
				projectID <= 0 || id <= 0 {
				t.Fatalf("invalid deployment link %q", attr.Val)
			}
			badges := dashboardElements(
				node.Parent.Parent,
				"class",
				"badge",
			)
			if _, duplicate := actual[id]; duplicate {
				t.Fatalf(
					"duplicate deployment %d in section %s",
					id,
					sectionID,
				)
			}
			actual[id] = strings.ReplaceAll(dashboardCount(t, badges), " ", "_")
		}
	}
	if !reflect.DeepEqual(actual, expected) {
		t.Fatalf(
			"section %s rows/statuses=%v, want %v",
			sectionID,
			actual,
			expected,
		)
	}
}

func dashboardElements(node *html.Node, key, value string) []*html.Node {
	var result []*html.Node
	for _, attr := range node.Attr {
		if attr.Key == key &&
			(value == "" || strings.Contains(" "+attr.Val+" ", " "+value+" ")) {
			result = append(result, node)
		}
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		result = append(result, dashboardElements(child, key, value)...)
	}
	return result
}

func dashboardText(node *html.Node) string {
	if node.Type == html.TextNode {
		return node.Data
	}
	var text strings.Builder
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		text.WriteString(dashboardText(child))
	}
	return text.String()
}

func dashboardDocument(t *testing.T, body string) *html.Node {
	t.Helper()
	document, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return document
}

func dashboardCount(t *testing.T, nodes []*html.Node) string {
	t.Helper()
	if len(nodes) != 1 {
		t.Fatalf("expected one dashboard count, got %d", len(nodes))
	}
	return strings.TrimSpace(dashboardText(nodes[0]))
}

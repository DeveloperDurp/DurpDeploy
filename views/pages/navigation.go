package pages

import "github.com/a-h/templ"

// Follow a form's redirect in the same shell as a page link.
var pageNavigation = templ.Attributes{
	"hx-boost":        "true",
	"hx-target":       "#page-content",
	"hx-select":       "#page-content",
	"hx-select-oob":   "#app-navbar",
	"hx-swap":         "outerHTML show:window:top",
	"hx-indicator":    "#navigation-loading",
	"hx-disabled-elt": "find button[type=submit]",
}

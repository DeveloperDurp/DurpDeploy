package handler_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestAlpineRegistryDefinesComplianceComponents(t *testing.T) {
	// Given
	bundlePath := filepath.Join("..", "..", "static", "js", "app.bundle.js")
	bundleBytes, err := os.ReadFile(bundlePath)
	if err != nil {
		t.Fatalf("read Alpine registry bundle: %v", err)
	}
	source := readComplianceRegistry(t, filepath.Join("..", ".."))
	bundle := string(bundleBytes)

	contracts := []alpineRegistryContract{
		{
			name:        "deploymentForm",
			constructor: `\(\)`,
			members: []string{
				"releaseChanged", "environmentChanged", "forceChanged",
				"submitLabel", "environmentAlreadyDeployed", "forceVisible",
			},
			methods: []string{
				"init", "environmentSearchSummary",
				"releaseChanged", "environmentChanged", "updateEnvironmentStatus",
				"forceChanged",
			},
		},
		{
			name:        "stepFormHost",
			constructor: `\(\)`,
			members: []string{
				"add",
				"handleEvent",
			},
			methods: []string{
				"beforeSwap",
				"afterSwap",
				"afterSettle",
				"editClosed",
				"add",
				"handleEvent",
			},
			events: []string{
				"step-form-add", "step-form-cancel", "step-form-edit",
			},
		},
		{
			name:        "stepEditor",
			constructor: `\(\)`,
			members: []string{
				"init", "input", "scroll", "fullscreen", "destroy",
			},
			methods: []string{
				"init", "input", "scroll", "fullscreen", "destroy",
			},
			cleanup: []string{"clearTimeout", ".abort()"},
		},
		{
			name:        "variablesPage",
			constructor: `\(\)`,
			members: []string{
				"focusCreate", "override", "focusAfterSwap", "init", "destroy",
			},
			methods: []string{
				"focusCreate", "override", "focusAfterSwap", "init", "destroy",
			},
			events:  []string{"htmx:afterSwap"},
			cleanup: []string{"removeEventListener"},
		},
		{
			name:        "deploymentStream",
			constructor: `\(\{ url, after, limit, byteLimit, olderBefore, stepKinds = \[\] \}\)`,
			members:     []string{"init", "message", "destroy"},
			methods:     []string{"init", "message", "destroy"},
			events:      []string{"complete"},
			cleanup:     []string{".close()"},
		},
	}

	// When / Then
	for _, contract := range contracts {
		t.Run(contract.name, func(t *testing.T) {
			assertAlpineRegistryContract(t, source, bundle, contract)
		})
	}

	if strings.Count(source, "Alpine.data('toast'") != 1 ||
		strings.Count(source, "Alpine.data('navbar'") != 1 {
		t.Error("registry must preserve one toast and one navbar factory")
	}
	toastPattern := regexp.MustCompile(
		`(?ms)Alpine\.data\('toast'.*?^\}\)\);`,
	)
	toast := toastPattern.FindString(source)
	if !strings.Contains(toast, "clearTimeout") ||
		!strings.Contains(toast, "removeEventListener") {
		t.Error("toast must clear its timer and global listeners on destroy")
	}
	if strings.Count(source, "Alpine.start()") != 1 ||
		!strings.HasSuffix(strings.TrimSpace(source), "Alpine.start()") {
		t.Error("registry must end with exactly one Alpine.start()")
	}
	if strings.Contains(source, "console.log") ||
		strings.Contains(bundle, "fullAlertClass called") {
		t.Error("production app source must not contain debug console logging")
	}
	assertAlpineRegistryOrder(t, source)

	hostPattern := regexp.MustCompile(
		`(?ms)Alpine\.data\('stepFormHost'.*?^\}\)\);`,
	)
	host := hostPattern.FindString(source)
	destroyEditor := strings.Index(host, "Alpine.destroyTree(child)")
	removeForm := strings.LastIndex(host, "replaceChildren()")
	if destroyEditor < 0 || removeForm < 0 || destroyEditor > removeForm {
		t.Error(
			"stepFormHost must synchronously destroy editors before removing the form",
		)
	}
}

func assertAlpineRegistryOrder(t *testing.T, source string) {
	t.Helper()
	registryOrder := []string{
		"toast", "navbar", "deploymentForm",
		"stepFormHost", "stepEditor", "variablesPage", "deploymentStream",
	}
	previous := strings.Index(source, "window.htmx = htmx")
	for _, name := range registryOrder {
		registration := "Alpine.data('" + name + "'"
		if strings.Count(source, registration) != 1 {
			t.Errorf("registry must define %s exactly once", name)
		}
		position := strings.Index(source, registration)
		if position <= previous {
			t.Errorf("registry order is invalid at %s", name)
		}
		previous = position
	}
	if strings.LastIndex(source, "Alpine.start()") <= previous {
		t.Error("Alpine.start() must follow all registry definitions")
	}
}

type alpineRegistryContract struct {
	name        string
	constructor string
	members     []string
	methods     []string
	events      []string
	cleanup     []string
}

func assertAlpineRegistryContract(
	t *testing.T,
	source, bundle string,
	contract alpineRegistryContract,
) {
	t.Helper()
	factory := readAlpineComponentFactory(t, source, contract)
	for _, member := range contract.members {
		memberPattern := regexp.MustCompile(
			`(?m)^\t(?:get )?` + member + `(?:\(|:)`,
		)
		if !memberPattern.MatchString(factory) {
			t.Errorf("%s does not expose %s", contract.name, member)
		}
	}
	methodPattern := regexp.MustCompile(
		`(?m)^\t([A-Za-z][A-Za-z0-9]*)\([^\n]*\) \{`,
	)
	matches := methodPattern.FindAllStringSubmatch(factory, -1)
	methods := make([]string, 0, len(matches))
	for _, match := range matches {
		methods = append(methods, match[1])
	}
	if !slices.Equal(methods, contract.methods) {
		t.Errorf(
			"%s methods = %v, want exactly %v",
			contract.name,
			methods,
			contract.methods,
		)
	}
	for _, event := range contract.events {
		if !strings.Contains(factory, `'`+event+`'`) {
			t.Errorf("%s does not own event %q", contract.name, event)
		}
	}
	for _, cleanup := range contract.cleanup {
		if !strings.Contains(factory, cleanup) {
			t.Errorf(
				"%s destroy contract lacks %q",
				contract.name,
				cleanup,
			)
		}
	}
	if !strings.Contains(bundle, contract.name) {
		t.Errorf("generated bundle is stale: missing %s", contract.name)
	}
}

func readAlpineComponentFactory(
	t *testing.T,
	source string,
	contract alpineRegistryContract,
) string {
	t.Helper()
	factoryPattern := regexp.MustCompile(
		`(?ms)Alpine\.data\('` + contract.name + `'\s*,\s*` +
			contract.constructor + `\s*=>\s*\(\{.*?^\}\)\);`,
	)
	factory := factoryPattern.FindString(source)
	if contract.name == "variablesPage" {
		if !strings.Contains(source,
			"import { createVariablesPage } from './variables.js'",
		) || !strings.Contains(
			source,
			"Alpine.data('variablesPage', () => createVariablesPage(focusFormField))",
		) {
			t.Fatal(
				"variablesPage module is not wired into the registry",
			)
		}
		module, err := os.ReadFile(filepath.Join(
			"..", "..", "static", "js", "variables.js",
		))
		if err != nil {
			t.Fatal(err)
		}
		factory = strings.ReplaceAll(string(module), "\n\t\t", "\n\t")
	}
	if factory == "" {
		t.Fatalf(
			"registry does not define %s with constructor %s",
			contract.name,
			contract.constructor,
		)
	}
	return factory
}

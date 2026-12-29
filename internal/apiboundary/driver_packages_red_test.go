package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const driverSemregModule = "github.com/Project-Helianthus/helianthus-semreg"

func driverSampleSource(imports []string, body string) string {
	var builder strings.Builder
	builder.WriteString("package sample\n\nimport (\n")
	for _, imported := range imports {
		fmt.Fprintf(&builder, "\t%q\n", imported)
	}
	builder.WriteString(")\n\n")
	builder.WriteString(body)
	return builder.String()
}

func driverBoundaryViolations(t *testing.T, source string) []string {
	t.Helper()
	root := newDriverRepository(t)
	writeDriverFile(t, root, "driver/sample/sample.go", source)
	_, violations, err := inspectGoBoundary(root)
	if err != nil {
		t.Fatal(err)
	}
	return withoutInventoryDrift(violations)
}

func withoutInventoryDrift(violations []string) []string {
	var kept []string
	for _, violation := range violations {
		if !strings.Contains(violation, "exports are missing from every inventory") {
			kept = append(kept, violation)
		}
	}
	return kept
}

func requireDriverAccepted(t *testing.T, source string) {
	t.Helper()
	if violations := driverBoundaryViolations(t, source); len(violations) != 0 {
		t.Fatalf("driver package was rejected: %v\n%s", violations, source)
	}
}

func requireDriverRejected(t *testing.T, source, fragment string) {
	t.Helper()
	violations := driverBoundaryViolations(t, source)
	for _, violation := range violations {
		if strings.Contains(violation, fragment) {
			return
		}
	}
	t.Fatalf("driver package was not rejected with %q; violations: %v\n%s", fragment, violations, source)
}

func TestDriverPackageAdmittedWithContractAndFacadeImports(t *testing.T) {
	source := driverSampleSource([]string{
		"context",
		driverSemregModule + "/semreg/v1",
		driverSemregModule + "/semreg/v1/catalog",
		driverSemregModule + "/semreg/v1/driver",
		driverSemregModule + "/semreg/v1/graph",
		driverSemregModule + "/semreg/v1/operation",
		driverSemregModule + "/semreg/v1/roweval",
		"example.test/registry/internal/eebusfacade",
	}, `type Instance struct{}

func NewInstance() Instance { return Instance{} }

func StartOutput(input driver.SemanticInput) error { return nil }
`)
	requireDriverAccepted(t, source)
}

func TestDriverPackageSemregImportPolicyIsExactLeafSet(t *testing.T) {
	for _, leaf := range []string{"semreg/v1", "semreg/v1/driver", "semreg/v1/roweval", "semreg/v1/catalog", "semreg/v1/operation", "semreg/v1/graph"} {
		t.Run("accepts "+leaf, func(t *testing.T) {
			requireDriverAccepted(t, driverSampleSource([]string{driverSemregModule + "/" + leaf}, "type Instance struct{}\n"))
		})
	}
	for _, other := range []string{"semreg/host", "semreg/runtime", "semreg/v1x", "semreg/v1/driverkit", "semreg/v1/rowevalx", "semreg/v1/graph/lens", "semreg/v1/catalog/internal", "semreg"} {
		t.Run("rejects "+other, func(t *testing.T) {
			requireDriverRejected(t, driverSampleSource([]string{driverSemregModule + "/" + other}, "type Instance struct{}\n"), "semreg")
		})
	}
}

func TestDriverPackagePinnedEEBusStackImportsAreAdmitted(t *testing.T) {
	requireDriverAccepted(t, driverSampleSource([]string{
		"github.com/Project-Helianthus/helianthus-eebus-go/api",
		"github.com/Project-Helianthus/helianthus-ship-go/logging",
		"github.com/Project-Helianthus/helianthus-spine-go/model",
		"github.com/enbility/eebus-go/api",
		"github.com/enbility/ship-go/api",
		"github.com/enbility/spine-go/model",
	}, "type Instance struct{}\n"))
}

func TestDriverPackageRejectsGatewayAndInternalImplementationImports(t *testing.T) {
	requireDriverRejected(t, driverSampleSource([]string{"github.com/Project-Helianthus/helianthus-gateway/internal/x"}, "type Instance struct{}\n"), "gateway")
	requireDriverRejected(t, driverSampleSource([]string{"example.test/registry/internal/eebusstore"}, "type Instance struct{}\n"), "internal implementation")
}

func TestDriverPackageFacadeImportRejectsExportedInternalType(t *testing.T) {
	requireDriverRejected(t, driverSampleSource([]string{"example.test/registry/internal/eebusfacade"}, "func Open(facade eebusfacade.Facade) {}\n"), "internal implementation")
}

func TestDriverPackageStartOutputMaySignSemanticInputOnlyFromDriverContract(t *testing.T) {
	requireDriverAccepted(t, driverSampleSource([]string{driverSemregModule + "/semreg/v1/driver"},
		"func StartOutput(input driver.SemanticInput) error { return nil }\n"))
	requireDriverRejected(t, driverSampleSource([]string{driverSemregModule + "/semreg/v1/driver"},
		"type SemanticInput interface{}\n"), "Semantic")
	requireDriverRejected(t, driverSampleSource([]string{driverSemregModule + "/semreg/v1/driver"},
		"type SemanticAlias = driver.SemanticInput\n"), "Semantic")
	requireDriverRejected(t, driverSampleSource([]string{driverSemregModule + "/semreg/v1/driver"},
		"func Other(input driver.SemanticInput) error { return nil }\n"), "Semantic")
	requireDriverRejected(t, driverSampleSource([]string{driverSemregModule + "/semreg/v1/driver"},
		"func StartOutput(input SemanticInput) error { return nil }\n"), "Semantic")
}

func TestDriverPackageRejectsPackageVariableInstance(t *testing.T) {
	requireDriverRejected(t, driverSampleSource(nil, "type Sample struct{}\n\nfunc NewSample() *Sample { return &Sample{} }\n\nvar Default = &Sample{}\n"), "instance")
	requireDriverRejected(t, driverSampleSource(nil, "type Sample struct{}\n\nfunc NewSample() *Sample { return &Sample{} }\n\nvar primary Sample\n"), "instance")
	requireDriverRejected(t, driverSampleSource(nil, "type Sample struct{}\n\nfunc NewSample() *Sample { return &Sample{} }\n\nvar Primary = NewSample()\n"), "instance")
}

func TestDriverPackageAcceptsExportedErrorVariable(t *testing.T) {
	requireDriverAccepted(t, driverSampleSource([]string{"errors"}, "var ErrClosed = errors.New(\"closed\")\n\nvar ErrDisabled error = errors.New(\"disabled\")\n"))
}

func TestDriverPackageRejectsTrustMutationExport(t *testing.T) {
	requireDriverRejected(t, driverSampleSource(nil, "func SetTrustMutation(value string) error { return nil }\n"), "TrustMutation")
}

func TestDriverPackageAcceptsPairingHookOnDriverType(t *testing.T) {
	requireDriverAccepted(t, driverSampleSource(nil, "type Sample struct{}\n\ntype OpenPairingWindowRequestV1 struct{}\n\nfunc (Sample) OpenPairingWindow(OpenPairingWindowRequestV1) error { return nil }\n"))
}

// hostPageViolations inspects one file that declares Factory and the given
// declarations, and imports the packages by the given import lines.
func hostPageViolations(t *testing.T, rel, pkg, imports, declarations string) []string {
	t.Helper()
	root := newDriverRepository(t)
	writeDriverFile(t, root, rel, "package "+pkg+"\n\n"+imports+"\n\ntype Factory struct{}\n\n"+declarations+"\n")
	_, violations, err := inspectGoBoundary(root)
	if err != nil {
		t.Fatal(err)
	}
	return withoutInventoryDrift(violations)
}

const (
	hostPageFile   = "driver/factory.go"
	hostPageImport = `import semdriver "` + driverSemregModule + `/semreg/v1/driver"`
	hostPageMethod = "func (f *Factory) PortalContribution(key semdriver.InstanceKey) ([]byte, error) { return nil, nil }"
	hostPageTerm   = "public API exposes forbidden boundary term Portal"
)

func TestDriverPackageAcceptsHostPageMethod(t *testing.T) {
	for name, source := range map[string][2]string{
		"import alias":       {hostPageImport, hostPageMethod},
		"import name":        {`import "` + driverSemregModule + `/semreg/v1/driver"`, strings.ReplaceAll(hostPageMethod, "semdriver.", "driver.")},
		"no parameter names": {hostPageImport, "func (*Factory) PortalContribution(semdriver.InstanceKey) ([]byte, error) { return nil, nil }"},
		"result names":       {hostPageImport, "func (*Factory) PortalContribution(semdriver.InstanceKey) (document []byte, err error) { return nil, nil }"},
	} {
		t.Run(name, func(t *testing.T) {
			if violations := hostPageViolations(t, hostPageFile, "driver", source[0], source[1]); len(violations) != 0 {
				t.Fatalf("host page method was rejected: %v", violations)
			}
		})
	}
}

// Each case differs from the admitted method in one property.
func TestDriverPackageRejectsEveryOtherPortalName(t *testing.T) {
	signature := func(parameters, results string) string {
		return "func (*Factory) PortalContribution(" + parameters + ") " + results + " { panic(0) }"
	}
	const key, page = "semdriver.InstanceKey", "([]byte, error)"
	for name, source := range map[string]struct{ file, pkg, imports, declarations string }{
		"package below driver":     {"driver/sample/sample.go", "sample", hostPageImport, hostPageMethod},
		"nested package driver":    {"driver/driver/factory.go", "driver", hostPageImport, hostPageMethod},
		"package outside driver":   {"eebusraw/factory.go", "eebusraw", hostPageImport, hostPageMethod},
		"module root":              {"factory.go", "eebusruntime", hostPageImport, hostPageMethod},
		"other name in driver":     {hostPageFile, "driver_test", hostPageImport, hostPageMethod},
		"function":                 {hostPageFile, "driver", hostPageImport, strings.Replace(hostPageMethod, "(f *Factory) ", "", 1)},
		"type":                     {hostPageFile, "driver", hostPageImport, "type PortalContribution func(semdriver.InstanceKey) ([]byte, error)"},
		"variable":                 {hostPageFile, "driver", hostPageImport, "var PortalContribution func(semdriver.InstanceKey) ([]byte, error)"},
		"constant":                 {hostPageFile, "driver", hostPageImport, "const PortalContribution = 1"},
		"value receiver":           {hostPageFile, "driver", hostPageImport, strings.Replace(hostPageMethod, "*Factory", "Factory", 1)},
		"other receiver":           {hostPageFile, "driver", hostPageImport, "type Instance struct{}\n\n" + strings.Replace(hostPageMethod, "*Factory", "*Instance", 1)},
		"no parameter":             {hostPageFile, "driver", hostPageImport, signature("", page)},
		"two parameters":           {hostPageFile, "driver", hostPageImport, signature(key+", "+key, page)},
		"two names, one type":      {hostPageFile, "driver", hostPageImport, signature("first, second "+key, page)},
		"variadic parameter":       {hostPageFile, "driver", hostPageImport, signature("..."+key, page)},
		"pointer parameter":        {hostPageFile, "driver", hostPageImport, signature("*"+key, page)},
		"other contract type":      {hostPageFile, "driver", hostPageImport, signature("semdriver.DriverKind", page)},
		"local key type":           {hostPageFile, "driver", hostPageImport, "type InstanceKey string\n\n" + signature("InstanceKey", page)},
		"key of another package":   {hostPageFile, "driver", `import semdriver "` + driverSemregModule + `/semreg/v1"`, hostPageMethod},
		"key without its import":   {hostPageFile, "driver", "", hostPageMethod},
		"no result":                {hostPageFile, "driver", hostPageImport, signature(key, "")},
		"document only":            {hostPageFile, "driver", hostPageImport, signature(key, "[]byte")},
		"other document type":      {hostPageFile, "driver", hostPageImport, signature(key, "(string, error)")},
		"other error type":         {hostPageFile, "driver", hostPageImport, signature(key, "([]byte, bool)")},
		"results in other order":   {hostPageFile, "driver", hostPageImport, signature(key, "(error, []byte)")},
		"third result":             {hostPageFile, "driver", hostPageImport, signature(key, "([]byte, error, error)")},
		"two documents, one type":  {hostPageFile, "driver", hostPageImport, signature(key, "(first, second []byte)")},
		"longer method name":       {hostPageFile, "driver", hostPageImport, strings.Replace(hostPageMethod, "PortalContribution", "PortalContributions", 1)},
		"other method name":        {hostPageFile, "driver", hostPageImport, strings.Replace(hostPageMethod, "PortalContribution", "PortalPage", 1)},
		"beside the host's method": {hostPageFile, "driver", hostPageImport, hostPageMethod + "\n\ntype PortalManifest struct{}"},
	} {
		t.Run(name, func(t *testing.T) {
			violations := hostPageViolations(t, source.file, source.pkg, source.imports, source.declarations)
			named := slices.DeleteFunc(slices.Clone(violations), func(violation string) bool {
				return !strings.HasSuffix(violation, hostPageTerm)
			})
			if len(named) != 1 {
				t.Fatalf("want one %q, violations: %v", hostPageTerm, violations)
			}
		})
	}
}

// The method's result types are matched by name, so they must be the predeclared
// ones. A declaration in any file of the package would replace them.
func TestDriverPackageRejectsRedeclaredHostPageResultType(t *testing.T) {
	for name, source := range map[string]struct {
		file, declaration string
		rejected          bool
	}{
		"byte in an earlier file":  {"driver/a.go", "type byte = int", true},
		"byte in a later file":     {"driver/z.go", "type byte = int", true},
		"defined byte":             {"driver/z.go", "type byte uint8", true},
		"error in an earlier file": {"driver/a.go", "type error = string", true},
		"error in a later file":    {"driver/z.go", "type error interface{ Error() string }", true},
		"other type":               {"driver/z.go", "type bytes = int", false},
		"test file":                {"driver/z_test.go", "type byte = int", false},
		"package below driver":     {"driver/sample/z.go", "type byte = int", false},
	} {
		t.Run(name, func(t *testing.T) {
			root := newDriverRepository(t)
			writeDriverFile(t, root, hostPageFile, "package driver\n\n"+hostPageImport+"\n\ntype Factory struct{}\n\n"+hostPageMethod+"\n")
			writeDriverFile(t, root, source.file, "package "+filepath.Base(filepath.Dir(source.file))+"\n\n"+source.declaration+"\n")
			_, violations, err := inspectGoBoundary(root)
			if err != nil {
				t.Fatal(err)
			}
			violations = withoutInventoryDrift(violations)
			if !source.rejected && len(violations) != 0 {
				t.Fatalf("declaration was rejected: %v", violations)
			}
			if source.rejected && (len(violations) != 1 || !strings.HasPrefix(violations[0], source.file+":3: ") || !strings.Contains(violations[0], "must not redeclare")) {
				t.Fatalf("want one redeclaration violation in %s: %v", source.file, violations)
			}
		})
	}
}

// The admitted name does not lift the checks of the method's types or imports.
func TestDriverPackageChecksImportsBesideHostPageMethod(t *testing.T) {
	for imported, fragment := range map[string]string{
		"github.com/Project-Helianthus/helianthus-gateway/portal/contributionv1": "gateway",
		"example.test/registry/internal/eebusstore":                              "internal implementation",
		driverSemregModule + "/semreg/host":                                      "semreg",
	} {
		violations := hostPageViolations(t, hostPageFile, "driver", hostPageImport+"\n\nimport _ \""+imported+"\"", hostPageMethod)
		if len(violations) != 1 || !strings.Contains(violations[0], fragment) {
			t.Errorf("import of %s beside the host page method: %v", imported, violations)
		}
	}
}

func newDriverRepository(t *testing.T) string {
	t.Helper()
	previousNames := exportInventoryNames
	exportInventoryNames = slices.DeleteFunc(slices.Clone(previousNames), func(name string) bool {
		return name == "driver.txt" || name == "peer_driver.txt"
	})
	t.Cleanup(func() { exportInventoryNames = previousNames })
	root := t.TempDir()
	writeDriverFile(t, root, "go.mod", "module example.test/registry\n\ngo 1.22.0\n")
	writeDriverFile(t, root, "eebusraw/doc.go", "package eebusraw\n")
	return root
}

func writeDriverFile(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func initDriverGitRepository(t *testing.T, root string) {
	t.Helper()
	for _, args := range [][]string{{"init", "-q"}, {"add", "--", "."}} {
		command := exec.Command("git", args...)
		command.Dir = root
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, output)
		}
	}
}

func TestDriverPackageRejectsPackageCollectionOfInstances(t *testing.T) {
	requireDriverRejected(t, driverSampleSource(nil, "type Sample struct{}\n\nfunc NewSample() *Sample { return &Sample{} }\n\nvar fleet []*Sample\n"), "instance")
	requireDriverRejected(t, driverSampleSource(nil, "type Sample struct{}\n\nfunc NewSample() *Sample { return &Sample{} }\n\nvar fleet = []*Sample{{}}\n"), "instance")
	requireDriverRejected(t, driverSampleSource(nil, "type Sample struct{}\n\nfunc NewSample() *Sample { return &Sample{} }\n\nvar fleet = make([]*Sample, 0)\n"), "instance")
	requireDriverRejected(t, driverSampleSource(nil, "type Sample struct{}\n\nfunc NewSample() *Sample { return &Sample{} }\n\nvar byName map[string]*Sample\n"), "instance")
	requireDriverRejected(t, driverSampleSource(nil, "type Sample struct{}\n\nfunc NewSample() *Sample { return &Sample{} }\n\nvar pair [2]Sample\n"), "instance")
}

func TestDriverPackageAcceptsExportedNonInstanceCollections(t *testing.T) {
	requireDriverAccepted(t, driverSampleSource([]string{"errors"}, "var ErrAll = []error{errors.New(\"closed\")}\n\nvar Names []string\n"))
}

func TestDriverPackageAcceptsExportedPlainValueVariables(t *testing.T) {
	requireDriverAccepted(t, driverSampleSource(nil, "type OpenPairingWindowRequestV1 struct{}\n\nvar Ready OpenPairingWindowRequestV1\n\nvar selectors []OpenPairingWindowRequestV1\n\nvar byName = map[string]OpenPairingWindowRequestV1{}\n"))
	requireDriverAccepted(t, driverSampleSource(nil, "type PeerSelector struct{ Name string }\n\nvar Any = PeerSelector{}\n\nvar Many = [2]*PeerSelector{}\n"))
	requireDriverAccepted(t, driverSampleSource([]string{"errors"}, "type Sample struct{}\n\nfunc NewSample() *Sample { return &Sample{} }\n\ntype closedError struct{}\n\nfunc (closedError) Error() string { return \"closed\" }\n\nfunc newClosed() closedError { return closedError{} }\n\nvar ErrClosed error = newClosed()\n\nvar ErrOther = errors.New(\"other\")\n"))
}

func TestDriverPackageRejectsPackageInstanceFromImportedConstructor(t *testing.T) {
	requireDriverRejected(t, driverSampleSource([]string{"github.com/enbility/eebus-go/service"}, "var Primary = service.NewService(nil, nil, nil)\n"), "instance")
	requireDriverRejected(t, driverSampleSource([]string{"github.com/enbility/eebus-go/service"}, "var fleet = []any{service.NewService(nil, nil, nil)}\n\nvar Second = service.NewService(nil, nil, nil)\n"), "Second")
	requireDriverAccepted(t, driverSampleSource([]string{"bytes", "errors"}, "var Buffer = bytes.NewBuffer(nil)\n\nvar ErrX = errors.New(\"x\")\n"))
}

package resolver

import (
	"reflect"
	"testing"
)

func TestListAliasesReturnsDaemonRegistryNamesInStableOrder(t *testing.T) {
	configDir := t.TempDir()
	registerResolverAlias(t, configDir, "zeta", "/tmp/zeta")
	registerResolverAlias(t, configDir, "alpha", "/tmp/alpha")
	names, err := ListAliases()
	if err != nil {
		t.Fatalf("ListAliases: %v", err)
	}
	if want := []string{"alpha", "zeta"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("ListAliases = %v, want %v", names, want)
	}
}

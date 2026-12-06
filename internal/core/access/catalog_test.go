package access

import (
	"reflect"
	"testing"
)

func TestResolve(t *testing.T) {
	catalog := Catalog{
		Scope:       "test",
		Permissions: []string{"a.read", "a.write", "b.read", "b.write", "c.read", "loop.one", "loop.two"},
		Implications: map[string][]string{
			"a.write":     {"a.read", "ghost.read"},
			"b.write":     {"b.read", "a.write"},
			"c.read":      {"c.read"},
			"loop.one":    {"loop.two"},
			"loop.two":    {"loop.one"},
			"ghost.write": {"c.read"},
		},
		Roles: []Role{
			{Name: "writer", Permissions: []string{"b.write"}},
			{Name: "reader", Permissions: []string{"a.read", "c.read"}},
			{Name: "looper", Permissions: []string{"loop.one"}},
			{Name: "ghost", Permissions: []string{"ghost.write", "unknown"}},
		},
	}
	tests := []struct {
		name  string
		roles []string
		want  []string
	}{
		{name: "direct grants", roles: []string{"reader"}, want: []string{"a.read", "c.read"}},
		{name: "transitive closure", roles: []string{"writer"}, want: []string{"a.read", "a.write", "b.read", "b.write"}},
		{name: "converging roles", roles: []string{"writer", "reader"}, want: []string{"a.read", "a.write", "b.read", "b.write", "c.read"}},
		{name: "cycle terminates", roles: []string{"looper"}, want: []string{"loop.one", "loop.two"}},
		{name: "unknown role grants nothing", roles: []string{"admin"}, want: []string{}},
		{name: "unknown keys confer nothing", roles: []string{"ghost"}, want: []string{}},
		{name: "no role", roles: nil, want: []string{}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := Resolve(catalog, test.roles).Keys(); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("Resolve(%v) = %v, want %v", test.roles, got, test.want)
			}
		})
	}
}

func TestAssignable(t *testing.T) {
	catalog := Catalog{
		Scope:        "test",
		Permissions:  []string{"team.read", "team.manage", "tenants.read", "tenants.edit"},
		Implications: map[string][]string{"team.manage": {"team.read"}, "tenants.edit": {"tenants.read"}},
		Roles: []Role{
			{Name: "admin", Permissions: []string{"team.manage", "tenants.edit"}},
			{Name: "editor", Permissions: []string{"tenants.edit"}},
			{Name: "empty", Permissions: []string{"unknown"}},
		},
	}
	tests := []struct {
		name string
		held []string
		want []string
	}{
		{name: "the whole catalog assigns every role", held: []string{"team.read", "team.manage", "tenants.read", "tenants.edit"}, want: []string{"admin", "editor", "empty"}},
		{name: "an implied key must be held", held: []string{"team.manage", "tenants.edit"}, want: []string{"empty"}},
		{name: "a team manager without the rest cannot assign admin", held: []string{"team.read", "team.manage", "tenants.read"}, want: []string{"empty"}},
		{name: "a narrower set assigns the narrower role", held: []string{"tenants.read", "tenants.edit"}, want: []string{"editor", "empty"}},
		{name: "nothing held", held: nil, want: []string{"empty"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := Assignable(catalog, test.held); !reflect.DeepEqual(got, test.want) {
				t.Fatalf("Assignable(%v) = %v, want %v", test.held, got, test.want)
			}
		})
	}
	if got := Assignable(Catalog{}, []string{"team.manage"}); got != nil {
		t.Fatalf("an empty catalog assigns %v", got)
	}
}

func TestPermissionSetHas(t *testing.T) {
	set := Resolve(Catalog{Permissions: []string{"a.read"}, Roles: []Role{{Name: "r", Permissions: []string{"a.read"}}}}, []string{"r"})
	if !set.Has("a.read") || set.Has("a.write") {
		t.Fatalf("Has: got %v", set.Keys())
	}
	if (PermissionSet{}).Has("a.read") {
		t.Fatal("the zero set holds nothing")
	}
}

func TestStoredRolesResolveLikeBuiltIns(t *testing.T) {
	catalog := Catalog{
		Scope:        "test",
		Permissions:  []string{"team.read", "team.manage", "tenants.read", "tenants.edit"},
		Implications: map[string][]string{"team.manage": {"team.read"}, "tenants.edit": {"tenants.read"}},
		Roles: []Role{
			{Name: "admin", Permissions: []string{"team.manage", "tenants.edit"}},
			{Name: "custom:editor", Permissions: []string{"tenants.edit", "removed.key"}},
			{Name: "custom:empty"},
		},
	}
	if got := Resolve(catalog, []string{"custom:editor"}).Keys(); !reflect.DeepEqual(got, []string{"tenants.edit", "tenants.read"}) {
		t.Fatalf("a stored role resolves to %v", got)
	}
	if got := Resolve(catalog, []string{"custom:gone"}).Keys(); len(got) != 0 {
		t.Fatalf("a missing reference grants %v", got)
	}
	// A known empty role grants nothing, yet anyone may assign it; a missing
	// reference is never assignable.
	if got := Assignable(catalog, []string{"tenants.read", "tenants.edit"}); !reflect.DeepEqual(got, []string{"custom:editor", "custom:empty"}) {
		t.Fatalf("Assignable = %v", got)
	}
}

func TestCloseAndImpliedBy(t *testing.T) {
	catalog := Catalog{
		Scope:        "test",
		Permissions:  []string{"a.read", "a.write", "b.read", "b.write"},
		Implications: map[string][]string{"a.write": {"a.read"}, "b.write": {"b.read", "a.write"}, "ghost.write": {"a.read"}},
	}
	if got := Close(catalog, []string{"b.write", "ghost.write"}).Keys(); !reflect.DeepEqual(got, []string{"a.read", "a.write", "b.read", "b.write"}) {
		t.Fatalf("Close = %v", got)
	}
	if got := Close(catalog, []string{"ghost.write"}).Keys(); len(got) != 0 {
		t.Fatalf("an unknown key implied %v", got)
	}
	if got := ImpliedBy(catalog, []string{"a.read", "a.write", "b.write", "ghost.write"}, "a.read"); !reflect.DeepEqual(got, []string{"a.write", "b.write"}) {
		t.Fatalf("ImpliedBy = %v", got)
	}
	if got := ImpliedBy(catalog, []string{"a.read"}, "a.read"); got != nil {
		t.Fatalf("a key implies itself: %v", got)
	}
}

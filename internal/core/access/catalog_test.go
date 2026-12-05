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

func TestPermissionSetHas(t *testing.T) {
	set := Resolve(Catalog{Permissions: []string{"a.read"}, Roles: []Role{{Name: "r", Permissions: []string{"a.read"}}}}, []string{"r"})
	if !set.Has("a.read") || set.Has("a.write") {
		t.Fatalf("Has: got %v", set.Keys())
	}
	if (PermissionSet{}).Has("a.read") {
		t.Fatal("the zero set holds nothing")
	}
}

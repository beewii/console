package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/beewii/console/internal/adapter/driven/pluginhost"
	httpadapter "github.com/beewii/console/internal/adapter/driving/http"
	"github.com/beewii/console/internal/config"
	pluginsdomain "github.com/beewii/console/internal/core/plugins/domain"
	"github.com/beewii/console/pkg/pluginsdk"
)

func TestPluginUIMapsTheManagerErrors(t *testing.T) {
	if (pluginUI{}).host() != nil {
		t.Fatal("a missing manager is not a nil plugin host")
	}
	manager := pluginhost.New(pluginhost.Options{Logger: slog.New(slog.DiscardHandler)})
	host := pluginUI{manager: manager}.host()
	if plugins := host.List(); len(plugins) != 0 {
		t.Fatalf("plugins = %v", plugins)
	}
	if _, err := host.UITarget(t.Context(), "missing", pluginsdk.ScopeTenant); !errors.Is(err, httpadapter.ErrPluginNotFound) || !errors.Is(err, pluginhost.ErrNotFound) {
		t.Fatalf("error = %v, want both not-found errors", err)
	}
}

func TestPluginsUninstallCommand(t *testing.T) {
	var output bytes.Buffer
	var got string
	command := New(Options{
		Out:        &output,
		Err:        io.Discard,
		LoadConfig: func() (config.Config, error) { return config.Config{PluginsDir: "/plugins"}, nil },
		UninstallPlugin: func(_ context.Context, cfg config.Config, _ *slog.Logger, name string) error {
			if cfg.PluginsDir != "/plugins" {
				t.Errorf("config = %+v", cfg)
			}
			got = name
			return nil
		},
	})
	command.SetArgs([]string{"plugins", "uninstall", "example"})
	if err := command.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if got != "example" || !strings.Contains(output.String(), "Plugin example uninstalled") {
		t.Fatalf("name = %q, output = %q", got, output.String())
	}

	failure := errors.New("OnUninstall refused")
	command = New(Options{Out: io.Discard, Err: io.Discard, LoadConfig: func() (config.Config, error) { return config.Config{}, nil }, UninstallPlugin: func(context.Context, config.Config, *slog.Logger, string) error { return failure }})
	command.SetArgs([]string{"plugins", "uninstall", "example"})
	if err := command.Execute(); !errors.Is(err, failure) {
		t.Fatalf("Execute() error = %v, want the uninstall failure", err)
	}
	command = New(Options{Out: io.Discard, Err: io.Discard})
	command.SetArgs([]string{"plugins", "uninstall"})
	if err := command.Execute(); err == nil {
		t.Fatal("uninstall without a name succeeded")
	}
}

func TestUninstallPluginNeedsThePluginsDirectory(t *testing.T) {
	if err := uninstallPlugin(t.Context(), config.Config{}, slog.New(slog.DiscardHandler), "example"); err == nil || !strings.Contains(err.Error(), "CONSOLE_PLUGINS_DIR") {
		t.Fatalf("error = %v", err)
	}
}

func TestPluginsOfferCommand(t *testing.T) {
	for _, tt := range []struct {
		args []string
		want pluginsdomain.Offer
	}{
		{args: []string{"--none"}, want: pluginsdomain.Offer{Plugin: "example", Audience: pluginsdomain.AudienceNone}},
		{args: []string{"--all"}, want: pluginsdomain.Offer{Plugin: "example", Audience: pluginsdomain.AudienceAll}},
		{args: []string{"--tenant", "a", "--tenant", "b"}, want: pluginsdomain.Offer{Plugin: "example", Audience: pluginsdomain.AudienceListed, Tenants: []string{"a", "b"}}},
	} {
		var got pluginsdomain.Offer
		var output bytes.Buffer
		command := New(Options{Out: &output, Err: io.Discard, LoadConfig: func() (config.Config, error) { return config.Config{}, nil }, OfferPlugin: func(_ context.Context, _ config.Config, _ *slog.Logger, offer pluginsdomain.Offer) error {
			got = offer
			return nil
		}})
		command.SetArgs(append([]string{"plugins", "offer", "example"}, tt.args...))
		if err := command.Execute(); err != nil {
			t.Fatalf("%v: %v", tt.args, err)
		}
		if got.Plugin != tt.want.Plugin || got.Audience != tt.want.Audience || !slices.Equal(got.Tenants, tt.want.Tenants) || !strings.Contains(output.String(), "Offer of plugin example saved") {
			t.Fatalf("%v: offer = %+v, output %q", tt.args, got, output.String())
		}
	}
	for _, args := range [][]string{{}, {"--none", "--all"}, {"--all", "--tenant", "a"}} {
		command := New(Options{Out: io.Discard, Err: io.Discard, LoadConfig: func() (config.Config, error) { return config.Config{}, nil }, OfferPlugin: func(context.Context, config.Config, *slog.Logger, pluginsdomain.Offer) error {
			t.Fatal("an invalid command offered")
			return nil
		}})
		command.SetArgs(append([]string{"plugins", "offer", "example"}, args...))
		if err := command.Execute(); err == nil {
			t.Fatalf("%v: no error", args)
		}
	}
	if err := offerPlugin(t.Context(), config.Config{}, slog.New(slog.DiscardHandler), pluginsdomain.Offer{Plugin: "example"}); err == nil || !strings.Contains(err.Error(), "CONSOLE_PLUGINS_DIR") {
		t.Fatalf("offer without plugins: %v", err)
	}
}

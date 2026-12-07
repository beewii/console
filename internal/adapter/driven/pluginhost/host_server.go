package pluginhost

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	platformdomain "github.com/beewii/console/internal/core/platform/domain"
	tenantdomain "github.com/beewii/console/internal/core/tenancy/domain"
	"github.com/beewii/console/pkg/pluginsdk"
	"github.com/beewii/console/pkg/pluginsdk/pluginv1"
)

// Settings stores the settings of plugins, per tenant and per instance.
type Settings interface {
	Config(ctx context.Context, tenantID, plugin string) (string, error)
	SaveConfig(ctx context.Context, tenantID, plugin, config string) error
	Secret(ctx context.Context, tenantID, plugin, key string) (string, bool, error)
	SetSecret(ctx context.Context, tenantID, plugin, key, value string) error
	DeleteSecret(ctx context.Context, tenantID, plugin, key string) error
	InstanceConfig(ctx context.Context, plugin string) (string, error)
	SaveInstanceConfig(ctx context.Context, plugin, config string) error
	InstanceSecret(ctx context.Context, plugin, key string) (string, bool, error)
	SetInstanceSecret(ctx context.Context, plugin, key, value string) error
	DeleteInstanceSecret(ctx context.Context, plugin, key string) error
}

// Tenancy runs the tenancy commands of platform plugins. plugin is the
// verified name of the calling plugin, never a value it sends, and requestID
// connects the journal records of one call.
type Tenancy interface {
	CreateTenant(ctx context.Context, plugin, requestID string, tenant pluginsdk.NewTenant) (string, error)
	SetTenantStatus(ctx context.Context, plugin, requestID, tenantID, status string) error
	ScheduleTenantDeletion(ctx context.Context, plugin, requestID, tenantID string) error
	CancelTenantDeletion(ctx context.Context, plugin, requestID, tenantID string) error
	SetTenantLimits(ctx context.Context, plugin, requestID, tenantID string, maxActiveMembers uint32) error
}

// commandResources are the resource families each command writes, which the
// console must own locally: CreateTenant opens a tenant with its domain,
// owner account, Home organization and membership.
var commandResources = map[string][]string{
	pluginsdk.CommandCreateTenant:           {"tenant", "tenant_domain", "organization", "member", "organization_membership"},
	pluginsdk.CommandSetTenantStatus:        {"tenant"},
	pluginsdk.CommandScheduleTenantDeletion: {"tenant"},
	pluginsdk.CommandCancelTenantDeletion:   {"tenant"},
	pluginsdk.CommandSetTenantLimits:        {"tenant"},
}

// Activations reports whether a tenant enabled a tenant plugin, as
// committed.
type Activations interface {
	IsEnabled(ctx context.Context, tenantID, plugin string) (bool, error)
}

var (
	tenantIDPattern  = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	secretKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,62}$`)
)

// hostServer serves the Host service on the broker connection of one plugin.
// plugin is the verified name of that plugin, never a value the plugin sends,
// so a plugin reaches its own settings only. A tenant plugin reaches those of
// the tenants that enabled it only: tenantScope and commands are set from the
// validated manifest of the process before the service is served, so a
// restarted process never runs on the declaration of the previous one.
// ownership is the writer of each resource family, as configured.
type hostServer struct {
	pluginv1.UnimplementedHostServer
	plugin      string
	settings    Settings
	secrets     bool
	activations Activations
	tenantScope bool
	commands    map[string]bool
	tenancy     Tenancy
	ownership   map[string]string
	logger      *slog.Logger
}

func (s *hostServer) CreateTenant(ctx context.Context, request *pluginv1.CreateTenantRequest) (*pluginv1.CreateTenantResponse, error) {
	if err := s.checkCommand(pluginsdk.CommandCreateTenant, ""); err != nil {
		return nil, err
	}
	tenant := pluginsdk.NewTenant{Slug: request.GetSlug(), Name: request.GetName(), Domain: request.GetDomain(), OwnerEmail: request.GetOwnerEmail()}
	tenantID, err := s.tenancy.CreateTenant(ctx, s.plugin, newRequestID(), tenant)
	if err != nil {
		return nil, s.failure(ctx, "create tenant", err)
	}
	return &pluginv1.CreateTenantResponse{TenantId: tenantID}, nil
}

func (s *hostServer) SetTenantStatus(ctx context.Context, request *pluginv1.SetTenantStatusRequest) (*pluginv1.SetTenantStatusResponse, error) {
	if err := s.checkCommand(pluginsdk.CommandSetTenantStatus, request.GetTenantId()); err != nil {
		return nil, err
	}
	if request.GetStatus() != pluginsdk.TenantActive && request.GetStatus() != pluginsdk.TenantSuspended {
		return nil, status.Error(codes.InvalidArgument, "status must be active or suspended")
	}
	if err := s.tenancy.SetTenantStatus(ctx, s.plugin, newRequestID(), request.GetTenantId(), request.GetStatus()); err != nil {
		return nil, s.failure(ctx, "set tenant status", err)
	}
	return &pluginv1.SetTenantStatusResponse{}, nil
}

func (s *hostServer) ScheduleTenantDeletion(ctx context.Context, request *pluginv1.ScheduleTenantDeletionRequest) (*pluginv1.ScheduleTenantDeletionResponse, error) {
	if err := s.checkCommand(pluginsdk.CommandScheduleTenantDeletion, request.GetTenantId()); err != nil {
		return nil, err
	}
	if err := s.tenancy.ScheduleTenantDeletion(ctx, s.plugin, newRequestID(), request.GetTenantId()); err != nil {
		return nil, s.failure(ctx, "schedule tenant deletion", err)
	}
	return &pluginv1.ScheduleTenantDeletionResponse{}, nil
}

func (s *hostServer) CancelTenantDeletion(ctx context.Context, request *pluginv1.CancelTenantDeletionRequest) (*pluginv1.CancelTenantDeletionResponse, error) {
	if err := s.checkCommand(pluginsdk.CommandCancelTenantDeletion, request.GetTenantId()); err != nil {
		return nil, err
	}
	if err := s.tenancy.CancelTenantDeletion(ctx, s.plugin, newRequestID(), request.GetTenantId()); err != nil {
		return nil, s.failure(ctx, "cancel tenant deletion", err)
	}
	return &pluginv1.CancelTenantDeletionResponse{}, nil
}

func (s *hostServer) SetTenantLimits(ctx context.Context, request *pluginv1.SetTenantLimitsRequest) (*pluginv1.SetTenantLimitsResponse, error) {
	if err := s.checkCommand(pluginsdk.CommandSetTenantLimits, request.GetTenantId()); err != nil {
		return nil, err
	}
	if err := s.tenancy.SetTenantLimits(ctx, s.plugin, newRequestID(), request.GetTenantId(), request.GetMaxActiveMembers()); err != nil {
		return nil, s.failure(ctx, "set tenant limits", err)
	}
	return &pluginv1.SetTenantLimitsResponse{}, nil
}

// checkCommand admits a tenancy command before any store call: a platform
// plugin that declares it, a process that serves commands, a deployment that
// owns every resource family it writes locally and, but for CreateTenant, a
// canonical tenant ID.
func (s *hostServer) checkCommand(command, tenantID string) error {
	switch {
	case s.tenantScope:
		return status.Error(codes.PermissionDenied, "a tenant plugin calls no Host command")
	case !s.commands[command]:
		return status.Errorf(codes.PermissionDenied, "the plugin does not declare %s", command)
	case s.tenancy == nil:
		return status.Error(codes.FailedPrecondition, "this process serves no tenancy command")
	}
	for _, resource := range commandResources[command] {
		if s.ownership[resource] != "local" {
			return status.Errorf(codes.FailedPrecondition, "the console does not own %s resources locally", resource)
		}
	}
	if command != pluginsdk.CommandCreateTenant && !tenantIDPattern.MatchString(tenantID) {
		return status.Error(codes.InvalidArgument, "tenant ID must be a lowercase UUID")
	}
	return nil
}

// newRequestID returns the ID that connects the journal records of one call.
func newRequestID() string {
	var id [16]byte
	_, _ = rand.Read(id[:])
	return hex.EncodeToString(id[:])
}

func (s *hostServer) GetConfig(ctx context.Context, request *pluginv1.GetConfigRequest) (*pluginv1.GetConfigResponse, error) {
	if err := s.check(ctx, request.GetTenantId(), "", false); err != nil {
		return nil, err
	}
	config, err := s.settings.Config(ctx, request.GetTenantId(), s.plugin)
	if err != nil {
		return nil, s.failure(ctx, "read plugin config", err)
	}
	return &pluginv1.GetConfigResponse{ConfigJson: config}, nil
}

func (s *hostServer) SaveConfig(ctx context.Context, request *pluginv1.SaveConfigRequest) (*pluginv1.SaveConfigResponse, error) {
	if err := s.check(ctx, request.GetTenantId(), "", false); err != nil {
		return nil, err
	}
	config := request.GetConfigJson()
	if err := checkConfig(config); err != nil {
		return nil, err
	}
	if err := s.settings.SaveConfig(ctx, request.GetTenantId(), s.plugin, config); err != nil {
		return nil, s.failure(ctx, "save plugin config", err)
	}
	return &pluginv1.SaveConfigResponse{}, nil
}

func (s *hostServer) GetSecret(ctx context.Context, request *pluginv1.GetSecretRequest) (*pluginv1.GetSecretResponse, error) {
	if err := s.check(ctx, request.GetTenantId(), request.GetKey(), true); err != nil {
		return nil, err
	}
	value, found, err := s.settings.Secret(ctx, request.GetTenantId(), s.plugin, request.GetKey())
	if err != nil {
		return nil, s.failure(ctx, "read plugin secret", err)
	}
	return &pluginv1.GetSecretResponse{Value: value, Found: found}, nil
}

func (s *hostServer) SetSecret(ctx context.Context, request *pluginv1.SetSecretRequest) (*pluginv1.SetSecretResponse, error) {
	if err := s.check(ctx, request.GetTenantId(), request.GetKey(), true); err != nil {
		return nil, err
	}
	if len(request.GetValue()) > pluginsdk.MaxPayloadSize {
		return nil, status.Error(codes.InvalidArgument, "secret exceeds 64 KiB")
	}
	if err := s.settings.SetSecret(ctx, request.GetTenantId(), s.plugin, request.GetKey(), request.GetValue()); err != nil {
		return nil, s.failure(ctx, "save plugin secret", err)
	}
	return &pluginv1.SetSecretResponse{}, nil
}

func (s *hostServer) DeleteSecret(ctx context.Context, request *pluginv1.DeleteSecretRequest) (*pluginv1.DeleteSecretResponse, error) {
	if err := s.check(ctx, request.GetTenantId(), request.GetKey(), true); err != nil {
		return nil, err
	}
	if err := s.settings.DeleteSecret(ctx, request.GetTenantId(), s.plugin, request.GetKey()); err != nil {
		return nil, s.failure(ctx, "delete plugin secret", err)
	}
	return &pluginv1.DeleteSecretResponse{}, nil
}

func (s *hostServer) GetInstanceConfig(ctx context.Context, _ *pluginv1.GetInstanceConfigRequest) (*pluginv1.GetConfigResponse, error) {
	if err := s.checkInstance("", false); err != nil {
		return nil, err
	}
	config, err := s.settings.InstanceConfig(ctx, s.plugin)
	if err != nil {
		return nil, s.failure(ctx, "read plugin instance config", err)
	}
	return &pluginv1.GetConfigResponse{ConfigJson: config}, nil
}

func (s *hostServer) SaveInstanceConfig(ctx context.Context, request *pluginv1.SaveInstanceConfigRequest) (*pluginv1.SaveConfigResponse, error) {
	if err := s.checkInstance("", false); err != nil {
		return nil, err
	}
	if err := checkConfig(request.GetConfigJson()); err != nil {
		return nil, err
	}
	if err := s.settings.SaveInstanceConfig(ctx, s.plugin, request.GetConfigJson()); err != nil {
		return nil, s.failure(ctx, "save plugin instance config", err)
	}
	return &pluginv1.SaveConfigResponse{}, nil
}

func (s *hostServer) GetInstanceSecret(ctx context.Context, request *pluginv1.GetInstanceSecretRequest) (*pluginv1.GetSecretResponse, error) {
	if err := s.checkInstance(request.GetKey(), true); err != nil {
		return nil, err
	}
	value, found, err := s.settings.InstanceSecret(ctx, s.plugin, request.GetKey())
	if err != nil {
		return nil, s.failure(ctx, "read plugin instance secret", err)
	}
	return &pluginv1.GetSecretResponse{Value: value, Found: found}, nil
}

func (s *hostServer) SetInstanceSecret(ctx context.Context, request *pluginv1.SetInstanceSecretRequest) (*pluginv1.SetSecretResponse, error) {
	if err := s.checkInstance(request.GetKey(), true); err != nil {
		return nil, err
	}
	if len(request.GetValue()) > pluginsdk.MaxPayloadSize {
		return nil, status.Error(codes.InvalidArgument, "secret exceeds 64 KiB")
	}
	if err := s.settings.SetInstanceSecret(ctx, s.plugin, request.GetKey(), request.GetValue()); err != nil {
		return nil, s.failure(ctx, "save plugin instance secret", err)
	}
	return &pluginv1.SetSecretResponse{}, nil
}

func (s *hostServer) DeleteInstanceSecret(ctx context.Context, request *pluginv1.DeleteInstanceSecretRequest) (*pluginv1.DeleteSecretResponse, error) {
	if err := s.checkInstance(request.GetKey(), true); err != nil {
		return nil, err
	}
	if err := s.settings.DeleteInstanceSecret(ctx, s.plugin, request.GetKey()); err != nil {
		return nil, s.failure(ctx, "delete plugin instance secret", err)
	}
	return &pluginv1.DeleteSecretResponse{}, nil
}

// checkConfig refuses a configuration that is too large or not a JSON
// object.
func checkConfig(config string) error {
	if len(config) > pluginsdk.MaxPayloadSize {
		return status.Error(codes.InvalidArgument, "config exceeds 64 KiB")
	}
	var object map[string]json.RawMessage
	if !strings.HasPrefix(strings.TrimSpace(config), "{") || json.Unmarshal([]byte(config), &object) != nil {
		return status.Error(codes.InvalidArgument, "config must be a JSON object")
	}
	return nil
}

// checkInstance validates an instance request like check, without a tenant.
func (s *hostServer) checkInstance(key string, secret bool) error {
	switch {
	case s.settings == nil:
		return status.Error(codes.FailedPrecondition, "plugin settings are not configured")
	case secret && !s.secrets:
		return status.Error(codes.FailedPrecondition, "plugin secrets are disabled")
	case secret && !secretKeyPattern.MatchString(key):
		return status.Error(codes.InvalidArgument, "secret key must match ^[a-z][a-z0-9_.-]{0,62}$")
	}
	return nil
}

// check validates the request before any store call. The tenant ID must be a
// canonical UUID because it is part of a secret's additional data. A tenant
// plugin reaches the tenants that enabled it only, as committed: any other,
// unknown ones included, is FailedPrecondition, also while OnEnable runs. A
// write checked here and committed after a concurrent disable lands as if it
// came first, since a disable keeps the settings.
func (s *hostServer) check(ctx context.Context, tenantID, key string, secret bool) error {
	if err := s.checkRequest(tenantID, key, secret); err != nil {
		return err
	}
	if !s.tenantScope {
		return nil
	}
	if s.activations == nil {
		return status.Error(codes.FailedPrecondition, "the plugin is not enabled for this tenant")
	}
	enabled, err := s.activations.IsEnabled(ctx, tenantID, s.plugin)
	if err != nil {
		return s.failure(ctx, "read plugin activation", err)
	}
	if !enabled {
		return status.Error(codes.FailedPrecondition, "the plugin is not enabled for this tenant")
	}
	return nil
}

func (s *hostServer) checkRequest(tenantID, key string, secret bool) error {
	switch {
	case s.settings == nil:
		return status.Error(codes.FailedPrecondition, "plugin settings are not configured")
	case secret && !s.secrets:
		return status.Error(codes.FailedPrecondition, "plugin secrets are disabled")
	case !tenantIDPattern.MatchString(tenantID):
		return status.Error(codes.InvalidArgument, "tenant ID must be a lowercase UUID")
	case secret && !secretKeyPattern.MatchString(key):
		return status.Error(codes.InvalidArgument, "secret key must match ^[a-z][a-z0-9_.-]{0,62}$")
	}
	return nil
}

// failure maps a store error to a status. Unexpected errors are logged and
// reported without details; values are never logged.
func (s *hostServer) failure(ctx context.Context, action string, err error) error {
	var invalid *tenantdomain.ValidationError
	var platformInvalid *platformdomain.ValidationError
	switch {
	case errors.As(err, &invalid):
		return status.Error(codes.InvalidArgument, invalid.Error())
	case errors.As(err, &platformInvalid):
		return status.Error(codes.InvalidArgument, platformInvalid.Error())
	case errors.Is(err, tenantdomain.ErrNotFound), errors.Is(err, platformdomain.ErrNotFound):
		return status.Error(codes.NotFound, "tenant not found")
	case errors.Is(err, tenantdomain.ErrDeleted):
		return status.Error(codes.FailedPrecondition, "tenant is pending deletion")
	case errors.Is(err, platformdomain.ErrConflict):
		return status.Error(codes.AlreadyExists, "the slug or the domain is taken")
	case errors.Is(err, platformdomain.ErrRefused):
		return status.Error(codes.FailedPrecondition, "the tenant's state does not allow this")
	}
	s.logger.ErrorContext(ctx, action, "plugin", s.plugin, "error", err)
	return status.Error(codes.Internal, "internal error")
}

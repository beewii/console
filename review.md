## Conclave review

**Verdict:** Changes requested  
**Pull request:** #5 — Control plane foundation  
**Revision:** `a2a11eb`  
**Reviewers:** 3/3 successful  
**Models:** claude-lead (claude-opus-5-5), claude-sonnet (claude-sonnet-5-5), opencode-minimax (minimax-coding-plan/MiniMax-M3)  

I checked the reviewer findings against the code at a2a11eb. Four integration problems are confirmed. First, the PR renames the database roles from go_saas_* to console_* by editing migrations 000004 through 000017 in place. No forward migration does this. Second, CONSOLE_APPSYNC_TIMEOUT accepts values up to 1 minute, but the public server's WriteTimeout is 30s. Above 30s, the whole applications page can fail. Third, the client reads capabilities from GET /v1/manifest. The repository's own docs say that response has exactly three fields and that capabilities are in ?profile=console-v1. A compliant application therefore always shows no capabilities. Fourth, the registry is only built and routed when the console administers tenancy locally (cfg.LocalAdministration() in serve.go, options.Standalone in handler.go). In managed mode it is silently skipped, which contradicts the vision. The remaining findings are minor maintainability, test and documentation notes. F3 was dropped: since Go 1.24, crypto/rand.Read never returns an error. F10 was dropped: the value is operator-owned and validated to http(s), so there is no impact.

### High severity findings

#### Accepted app sync timeout can exceed the public server WriteTimeout

**Location:** `internal/cli/serve.go:109`  
**Category:** correctness  
**Confidence:** 85%  
**Reported by:** codex-gpt, claude-sonnet  

validateApplications accepts AppSyncTimeout values from 1s up to 1 minute. The public server uses WriteTimeout: 30s. Directory.Overview gives each application its own context.WithTimeout(d.timeout), waits for all of them, and only then renders. Take a valid setting of 45s and one application that accepts connections but never responds. Rendering starts after the write deadline has expired, so the whole /platform/applications response fails, including the healthy applications. This defeats the per-application failure isolation the vision promises. There is also no caching or rate limiting: every page load fans out up to 3 mTLS calls per declared application.

**Evidence:** config.go:458 checks `c.AppSyncTimeout < time.Second || c.AppSyncTimeout > time.Minute`. serve.go:109 sets `WriteTimeout: 30 * time.Second`. directory.go waits with wg.Wait() before returning the states.

**Suggestion:** Cap AppSyncTimeout safely below the public WriteTimeout, or derive the Overview deadline from the request budget. Add a test with one stalled application and one healthy application at the boundary.

#### Role rename rewrites applied migrations with no upgrade path

**Location:** `internal/adapter/driven/persistence/migrations/000004_tenants_organizations.up.sql:1-210`  
**Category:** correctness  
**Confidence:** 80%  
**Reported by:** codex-gpt  

The PR changes the role names from go_saas, go_saas_app and go_saas_provisioner to console, console_app and console_provisioner. It does this by editing migrations that are already numbered and applied, from 000004 through 000017 (22 files). It covers the role-existence checks, ALTER FUNCTION ... OWNER TO, and the GRANTs. A database already at version 17 will not re-run these files, because Migrate only applies versions above the recorded one. If such a database switches to the new console_* credentials, those roles have no table or function privileges, so authentication, tenant resolution and provisioning break. There is no forward migration and no upgrade procedure, and README describes only the new role names.

**Evidence:** git diff 231cd7d..a2a11eb on migrations: 000004 now checks for the console roles and grants to console_app, replacing go_saas_app. The latest migration is still 000017. No go_saas reference remains anywhere in the repository.

**Suggestion:** Restore the historical migrations. Add a new numbered up/down migration that moves ownership and grants (or renames the roles) from go_saas_* to console_*, and document the upgrade step in README. If no deployed database exists, state that explicitly in the PR.

### Medium severity findings

#### Capabilities are read from a manifest field the contract disallows

**Location:** `internal/adapter/driven/appcovenant/client.go:60-73`  
**Category:** api  
**Confidence:** 90%  
**Reported by:** codex-gpt  

Client.Manifest decodes a 'capabilities' field from GET /v1/manifest. docs/provisioning-resources.md says that endpoint keeps the exact three-field App Covenant 0.1.0-draft.2 response, that the draft disallows additional fields, and that the full discovery profile is at GET /v1/manifest?profile=console-v1. As a result, a compliant application always shows no declared capabilities. That defeats the slice 1 goal stated in vision.md: 'the capabilities it declares'. The client test hides the mismatch because its manifest response includes the disallowed capabilities field.

**Evidence:** docs/provisioning-resources.md:5-8. client_test.go:117 serves a manifest with "capabilities":["events","ownership"].

**Suggestion:** Read capabilities from the profile document (?profile=console-v1) and test against the strict three-field manifest.

#### Registry is silently disabled in managed mode

**Location:** `internal/cli/serve.go:87-96`  
**Category:** correctness  
**Confidence:** 85%  
**Reported by:** codex-gpt, claude-sonnet  

The directory is only built inside `if cfg.LocalAdministration()`, and handler.go:133 only registers GET /platform/applications under `options.Standalone && options.Platform != nil`. In managed mode with the default ownership, CONSOLE_APPS still requires the certificate, key and CA files to validate. Yet the applications are never read, the route returns 404, and nothing is logged. docs/vision.md:81-86 states 'In both modes the console is the control plane of the applications it declares'.

**Evidence:** serve.go:88 `if cfg.LocalAdministration() {`. handler.go:133-135.

**Suggestion:** Build the directory and mount the platform-authorized read-only route independently of local tenancy administration. If that is not possible, reject or log declared applications in modes where they are unused.

### Low severity findings

#### Undocumented precedence when families and resources both name a family

**Location:** `internal/adapter/driven/appcovenant/client.go:91-97`  
**Category:** maintainability  
**Confidence:** 75%  
**Reported by:** opencode-minimax  

The decoder copies families first and then overwrites them with the resources entries. When both name the same family, the resource value wins silently. This precedence is neither documented nor tested.

#### No test for a health failure combined with an ownership failure on one application

**Location:** `internal/core/appsync/service/directory_test.go:49-87`  
**Category:** testing  
**Confidence:** 70%  
**Reported by:** opencode-minimax  

The tests set either HealthPath or OwnershipPath on each application, never both. As a result, the combined case is not covered: Status=Unhealthy is preserved while OwnershipCode is also set.

#### No test for overlapping families and resources in the ownership document

**Location:** `internal/adapter/driven/appcovenant/client_test.go:140-159`  
**Category:** testing  
**Confidence:** 65%  
**Reported by:** opencode-minimax  

Each document shape is tested on its own. No test covers a body where both shapes name the same family.

### Informational

#### No MaxConnsPerHost on the App Covenant transport

**Location:** `internal/adapter/driven/appcovenant/client.go:44-56`  
**Category:** performance  
**Confidence:** 60%  
**Reported by:** opencode-minimax  

The number of connections per host is unbounded. The practical impact is small, given at most 8 applications and bounded timeouts.

#### Validation continues after a duplicate ID

**Location:** `internal/config/config.go:480-489`  
**Category:** maintainability  
**Confidence:** 60%  
**Reported by:** opencode-minimax  

After reporting a duplicate application ID, validation keeps checking the same entry. The behavior is harmless, but the intent is not stated.

#### Ownership read still runs after a health failure

**Location:** `internal/core/appsync/service/directory.go:55-70`  
**Category:** performance  
**Confidence:** 60%  
**Reported by:** opencode-minimax  

After Health fails, the directory still calls Ownership on the same application. This costs one extra call, bounded by the per-application timeout.

#### CONSOLE_APPSYNC_* naming suggests synchronization already exists

**Location:** `docs/roadmap.md:71-101`  
**Category:** documentation  
**Confidence:** 50%  
**Reported by:** opencode-minimax  

Slice 1 only reads the directory; the sync worker arrives in slice 2. Without the roadmap, the env variable names could mislead operators.

#### Fragment emits its own title

**Location:** `internal/adapter/driving/http/applications.templ:13-14`  
**Category:** maintainability  
**Confidence:** 50%  
**Reported by:** opencode-minimax  

applicationsMain emits a <title> in addition to the one in the layout. This matches the existing page/main template pattern, probably to support HTMX title swaps.

---
_Run `20261019T201039Z-pr-5-4a792659`_

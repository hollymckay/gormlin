package main

// toolwiring.go — the host tool catalog window.go stage 2
// installs. Split from window.go for the 300-line house limit, the same way
// providers.go and hostready.go were split by earlier joins. Composition
// only: workspace-root resolution, the exec runtime table, the artifact
// store directory, and the registry of local tools behind one policy
// and one context-stamping rule.

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/jeffpierce/gormlin/internal/config"
	"github.com/jeffpierce/gormlin/internal/mcpcatalog"
	"github.com/jeffpierce/gormlin/internal/mcpresult"
	"github.com/jeffpierce/gormlin/internal/objects"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/secretstore"
	"github.com/jeffpierce/gormlin/internal/tools"
	toolsartifact "github.com/jeffpierce/gormlin/internal/tools/artifact"
	toolsexec "github.com/jeffpierce/gormlin/internal/tools/exec"
	toolsfs "github.com/jeffpierce/gormlin/internal/tools/fs"
	toolsjobs "github.com/jeffpierce/gormlin/internal/tools/jobs"
	toolsskill "github.com/jeffpierce/gormlin/internal/tools/skill"
	toolswebsearch "github.com/jeffpierce/gormlin/internal/tools/websearch"
	"github.com/jeffpierce/gormlin/internal/workspace"
)

// artifactsVirtualHost is the hostname the shell maps onto the artifact
// store (window.go stage 4). It is the host part of the frozen
// gormlin-artifacts:// URI scheme (internal/tools/artifacts.go
// artifactScheme; frontend transcriptModel.ts artifactImageSrc), so it is a
// constant here, not configuration.
const artifactsVirtualHost = "gormlin-artifacts"

// buildToolRegistry resolves the tool families' shared authorities and
// returns the populated registry plus the artifact store directory the shell
// maps. Runtime observations: one workspace-root line (the receipt shape
// internal/workspace/root.go documents), one line per exec runtime resolved
// or unresolved (runtimes.go logRuntime), and one artifact-store line.
func buildToolRegistry(ctx context.Context, cfg config.Config, standingID string, jobs seam.CommandJobs, jobFiles toolsjobs.FileLifecycle, authority *config.Authority, log *slog.Logger, readProjectBoundary func(context.Context, string, seam.OpaqueID) (*seam.ProjectReadBoundary, error)) (*tools.Registry, string, workspace.Root, error) {
	// Workspace root: the tools.workspace override wins; otherwise the git
	// toplevel enclosing the LAUNCH directory; otherwise the launch dir
	// itself (workspace.Resolve). The launch dir is the process working
	// directory — where the operator started gormlin, not the data root.
	// An app started without a folder of its own stands in "/"; it gets ~/Gormlin.
	root, err := resolveToolWorkspace(ctx, cfg, log)
	if err != nil {
		return nil, "", workspace.Root{}, fmt.Errorf("tools: resolve workspace root: %w", err)
	}
	log.InfoContext(ctx, "workspace root", "module", string(seam.ModuleTools), "receipt", true,
		"path", root.Path, "source", root.Source)

	// Runtime tables are derived from the accepted configuration revision. Prime
	// the current snapshot because this window can be composed after the config
	// consumer dispatcher has already delivered its revision. Priming starts the
	// shell discovery (about 0.7 s) in the background: chat does not need it, and
	// the first exec call or Admin runtime read waits for it (exec_runtime_cache.go await).
	runtimeCache := newExecRuntimeCache(authority, log)
	var table toolsexec.Table
	if authority == nil {
		overrides := make(map[toolsexec.ID]string, len(cfg.Tools.ExecRuntimes))
		for id, path := range cfg.Tools.ExecRuntimes {
			overrides[toolsexec.ID(id)] = path
		}
		table, _ = toolsexec.ResolveAll(toolsexec.Config{Overrides: overrides}, log)
	} else {
		authority.SetExecRuntimeStateReader(runtimeCache.readState)
		authority.SubscribeConsumer("exec-runtime-tables", runtimeCache.prime)
		if err := runtimeCache.prime(authority.Current()); err != nil {
			return nil, "", workspace.Root{}, fmt.Errorf("tools: prepare exec runtime table: %w", err)
		}
	}

	// Artifact store: <DataRoot>/artifacts (tools.Store.Put appends the
	// artifacts segment to its Root itself, so Store.Root is the data root
	// while the shell maps the artifacts directory). Created private (0700)
	// here so the shell's virtual-host mapping has a real folder from first
	// paint.
	artifactsDir := artifactsFolder(cfg.DataRoot)
	if err := os.MkdirAll(artifactsDir, 0o700); err != nil {
		return nil, "", workspace.Root{}, fmt.Errorf("tools: create artifact store: %w", err)
	}
	log.InfoContext(ctx, "tool artifact store ready", "module", string(seam.ModuleTools), "receipt", true,
		"path", artifactsDir, "virtual_host", artifactsVirtualHost)

	// Registry: clock, exec, jobs, web search and fs through the rich seam.
	// The tier policy reads each MCP server's read_only flag from the live configuration at decision time; the local-gui origin and the resolved
	// workspace root are stamped into ctx around every handler, because
	// RunToolLoop's dispatch context (dispatch.go, context.Background-derived)
	// knows nothing about provenance or the workspace — the composition
	// root supplies both, exactly once, uniformly for every family.
	review, err := mcpReviewTable()
	if err != nil {
		return nil, "", workspace.Root{}, fmt.Errorf("tools: %w", err)
	}
	policy := tools.TierPolicy{ComputerUseHolders: computerUseHolders(authority), MCPToolRead: func(server, tool string) bool {
		row, ok := review.Lookup(server, tool)
		return ok && row.Risk == mcpcatalog.RiskRead
	}, MCPServerReadOnly: func(server string) bool {
		if authority == nil || server == "" {
			return false
		}
		for _, configured := range authority.Current().Config.MCPServers {
			if configured.Name == server {
				return configured.ReadOnly
			}
		}
		return false
	}, DataRoot: cfg.DataRoot, CodexHome: cfg.CodexHome, ClaudeCredentialsPath: cfg.ClaudeCredentialsPath,
		HostPrograms:            configuredHostPrograms(authority, cfg, log),
		EnrolledCredentialFiles: enrolledCredentialFiles, SecurityRules: func() []seam.PermissionRule {
			// Project-tier reads take added folders from the live rules, so an
			// Admin edit applies to the next call.
			if authority == nil {
				return cfg.Security.Permissions
			}
			security, _ := authority.Security()
			return security.Permissions
		}}
	origin := tools.Origin{Kind: "local-gui", ID: standingID}
	stamp := func(h tools.RichHandler) tools.RichHandler {
		return func(callCtx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
			callCtx = tools.WithOriginFallback(callCtx, origin)
			callCtx = workspace.WithDefaultRoot(callCtx, root)
			return h(callCtx, call)
		}
	}

	reg := tools.NewRegistry(policy)
	tools.RegisterClock(reg)
	resultMapper := mcpresult.Mapper{Objects: objects.Store{Root: filepath.Join(cfg.DataRoot, "objects")}}
	confiner := newSandboxConfiner(authority, cfg, log)
	confiner.ReadProjectBoundary = readProjectBoundary
	execHandler := toolsexec.HandlerWithJobs(policy, table, nil, confiner, jobs, resultMapper)
	if authority != nil {
		execHandler = toolsexec.HandlerWithRuntimeResolver(policy, runtimeCache.resolve, nil, confiner, execContainerMode(authority, confiner, log), projectPwsh(log), jobs, resultMapper)
	}
	reg.RegisterRich(toolsexec.Definition(), stamp(execHandler))
	artifactStore := &toolsartifact.Store{Root: filepath.Join(cfg.DataRoot, "artifact-records"), Objects: objects.Store{Root: filepath.Join(cfg.DataRoot, "objects")}}
	reg.RegisterRich(toolsartifact.Definition(), stamp(toolsartifact.Handler(artifactStore)))
	reg.MustMountFamily(tools.JobsFamily, tools.Member{Def: toolsjobs.Definition(), Handler: stamp(toolsjobs.Handler(policy, jobs, jobFiles))})
	// registerStartupBrowserTools replaces this one with the browser its fallback needs.
	reg.RegisterRich(toolswebsearch.Definition(), stamp(webSearchHandler(authority, log, nil)))
	imageReads := &objects.Store{Root: filepath.Join(cfg.DataRoot, "objects")} // the store harness_screenshot and computer_use images use
	reg.RegisterRich(toolsfs.FamilyDefinition(), stamp(func(callCtx context.Context, call tools.ToolCall) (tools.ToolResult, error) {
		return toolsfs.Dispatch(toolsfs.WithImageObjects(callCtx, imageReads), policy, call.Arguments)
	}))
	reg.MustMountFamily(tools.IntrospectFamily, tools.Member{Prefix: "skill_", Def: toolsskill.Definition(), Handler: stamp(toolsskill.Handler())})
	return reg, artifactsDir, root, nil
}

func resolveToolWorkspace(ctx context.Context, cfg config.Config, log *slog.Logger) (workspace.Root, error) {
	launchDir, err := os.Getwd()
	if err != nil {
		return workspace.Root{}, fmt.Errorf("tools: resolve launch dir: %w", err)
	}
	if cfg.Tools.WorkspaceRoot != "" {
		ctx = workspace.Override(ctx, cfg.Tools.WorkspaceRoot)
	} else if launchDir == "/" {
		root, err := workspace.DefaultFolder()
		if err == nil {
			return root, nil
		}
		log.WarnContext(ctx, "default workspace folder unavailable", "module", string(seam.ModuleTools), "receipt", true,
			"effect", "agents work in /, the whole disk", "error", err.Error())
	}
	return workspace.Resolve(ctx, launchDir)
}

// webSearchHandler serves web_search from the live settings.
func webSearchHandler(authority *config.Authority, log *slog.Logger, load toolswebsearch.PageLoader) tools.RichHandler {
	return toolswebsearch.Handler(tools.TierPolicy{}, configuredBraveKey(authority, log), func() bool {
		return authority != nil && authority.Current().Config.WebSearchDuckDuckGoFallback
	}, load)
}

// configuredBraveKey reads the Brave key saved in Admin from the live
// configuration at each web_search call. A configuration that cannot be read is
// logged with its cause and reports no key, so the call then names the missing key.
func configuredBraveKey(authority *config.Authority, log *slog.Logger) func() string {
	return func() string {
		if authority == nil {
			return ""
		}
		snapshot, err := authority.Read(context.Background())
		if err != nil {
			log.Warn("web search key unavailable: configuration could not be read", "module", "tools.web_search", "cause", err.Error())
			return ""
		}
		key := snapshot.Config.WebSearchBraveKey
		if secretstore.IsProtected(key) {
			log.Error("web search key is saved but could not be opened; save it again in Admin > Integrations", "module", "tools.web_search", "store", secretstore.Method(),
				"cause", "stored_key_not_decryptable", "effect", "web_search_unavailable_until_key_saved_again")
			return ""
		}
		return key
	}
}

package exec

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/jeffpierce/gormlin/internal/procspawn"
	"github.com/jeffpierce/gormlin/internal/sandbox"
	"github.com/jeffpierce/gormlin/internal/sandbox/container"
	"github.com/jeffpierce/gormlin/internal/seam"
	"github.com/jeffpierce/gormlin/internal/tools"
	"github.com/jeffpierce/gormlin/internal/workspace"
)

// Prepared is the one resolved process description used by both foreground
// exec.run and the later command-job adapter. Spec.Env is an in-memory launch
// input only; callers must not persist or log it.
type Prepared struct {
	Spec             seam.JobProcessSpec
	RequestedRuntime string
	Runtime          string
	CWD              string
	// Container is set when the calling agent runs in a container sandbox;
	// Spec then starts the container runtime CLI.
	Container *container.Launch
	// Executable and Argv are the command as the model asked for it, before the
	// sandbox wrapped it; job records show these, Spec is what is launched.
	Executable string
	Argv       []string
	// Release removes the sandbox temp folder. It is nil when nothing was
	// created. The preparing caller owns it until successful job admission;
	// admitted executions keep it through waiter detach and tool return.
	Release func()
	// sharedGit is a linked worktree's shared git folder, which a Project
	// command reads and cannot write.
	sharedGit string
}

// Prepare resolves workspace, runtime, direct-vs-shell argv, and the
// policy-filtered environment without starting a process. Non-empty Args
// intentionally bypasses runtime lookup exactly as foreground Run does.
func (t *Tool) Prepare(ctx context.Context, p Params) (Prepared, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(p.Command) == "" {
		return Prepared{}, errors.New("exec: command is required")
	}

	cwd := strings.TrimSpace(p.Workdir)
	root := workspace.RootFromContext(ctx).Path
	execution := tools.ExecutionContextFrom(ctx)
	project := execution.PermissionTier.Tier == seam.PermissionTierProject
	if project && execution.WorkspaceRoot != "" {
		root = execution.WorkspaceRoot
	}
	if cwd == "" {
		cwd = root
	} else if !filepath.IsAbs(cwd) && root != "" {
		// A relative workdir means the workspace, not Gormlin's own process
		// directory; the permission tier checked this same joined path.
		cwd = filepath.Join(root, cwd)
	}
	if cwd == "" {
		if project {
			return Prepared{}, projectRefusal(ctx, "project_boundary_unavailable", "The host could not supply the Project-mode read boundary", nil)
		}
		return Prepared{}, fmt.Errorf("exec: no workdir supplied and no workspace root resolvable")
	}
	// A workdir that is missing or is not a directory is the caller's own typo
	// (usually a scratch folder it never created, or already removed). Answer
	// the caller here, before a job exists, so Diagnostics does not record a
	// host ERROR for a request the caller can fix itself.
	if info, statErr := os.Stat(cwd); statErr != nil || !info.IsDir() {
		slog.InfoContext(ctx, "exec refused a working directory that does not exist",
			"module", "tools.exec", "standing_agent_id", string(execution.StandingAgentID), "workdir", cwd,
			"cause", "workdir_missing", "effect", "no job was created; the caller is told the directory is missing")
		return Prepared{}, fmt.Errorf("The working directory %s does not exist.", cwd)
	}

	if project {
		if err := CheckMachineSecrets(); err != nil {
			return Prepared{}, projectRefusal(ctx, "machine_secret_readable", "Project-mode commands cannot run here", err)
		}
	}

	// Sandbox mode switch: a container agent never reaches the host runtime table.
	if t.containers != nil {
		// The runtime CLI runs on the host with the credential-filtered environment.
		hostEnv, _ := filterEnvironment(os.Environ())
		if prepared, ok, err := t.prepareContainer(ctx, p, root, cwd, hostEnv); ok {
			return prepared, err
		}
	}

	full := execution.PermissionTier.Tier == seam.PermissionTierFull
	var boundary *seam.ProjectReadBoundary
	if project {
		var err error
		boundary, err = t.projectBoundary(ctx, root, cwd, execution.StandingAgentID)
		if err != nil {
			return Prepared{}, err
		}
	}
	requestedRuntime := p.Runtime
	runtimeID := ""
	executable := p.Command
	args := append([]string(nil), p.Args...)
	if shell := operatorShell(); len(p.Args) == 0 && full && requestedRuntime == "" && shell != "" {
		// Full access with no runtime named: the operator's own login shell.
		runtimeID, executable, args = filepath.Base(shell), shell, []string{"-lc", p.Command}
	} else if len(p.Args) == 0 {
		runtimeID = requestedRuntime
		if runtimeID == "" {
			runtimeID = string(defaultRuntimeID())
		}
		r, err := t.runtimeFor(ctx, ID(runtimeID))
		if err != nil {
			return Prepared{}, err
		}
		executable = r.Path
		args = r.Argv(p.Command)
	}

	request := sandbox.Request{}
	if project {
		var err error
		if request, err = t.projectProgram(ctx, runtimeID, executable); err != nil {
			return Prepared{}, err
		}
		executable = request.Executable
	}

	spec := seam.JobProcessSpec{Executable: executable, Args: args, Env: nil, Workdir: cwd}
	var release func()
	if full {
		scratch, err := procspawn.WorkerTempRoot()
		if err != nil {
			return Prepared{}, err
		}
		spec.Env, release = procspawn.WorkerTempEnv(os.Environ(), scratch), func() {}
		logFullTierLaunch(ctx, string(execution.StandingAgentID), executable, cwd)
	} else if t.confiner == nil {
		spec.Env, _ = filterEnvironment(os.Environ())
	} else {
		if root == "" {
			root = cwd
		}
		policy := t.confiner.PolicyFor(string(execution.StandingAgentID), false, root)
		policy.Project, policy.OperationID, policy.ToolCallID = boundary, execution.OperationID, execution.ToolCallID
		request.Executable, request.Args = executable, args
		confined, err := t.confiner.Confine(policy, request)
		if err != nil {
			if project {
				if errors.Is(err, sandbox.ErrNoMechanism) {
					return Prepared{}, projectRefusal(ctx, "mechanism_unavailable", "The OS could not start a sandbox with the Project-mode read boundary", err)
				}
				var links *sandbox.LinkRefusal
				if errors.As(err, &links) {
					return Prepared{}, projectRefusal(ctx, links.Cause, "The command was not started", err)
				}
				return Prepared{}, projectRefusal(ctx, "policy_setup_failed", "The host could not prepare the Project-mode read boundary", err)
			}
			return Prepared{}, fmt.Errorf("exec: %w", err)
		}
		spec.OnStarted, spec.OnLaunchThread, spec.WindowsEnvironment = confined.OnStarted, confined.OnLaunchThread, confined.Environment
		spec.Executable, spec.Args, spec.Env, release = confined.Executable, confined.Args, confined.Env, confined.Release
		spec.Confinement, spec.TempDir = confined.Confinement, confined.Temp
	}
	if runtime.GOOS == "windows" && runtimeID == string(Cmd) {
		// The Windows sandbox changes the token, not the resolved command.
		spec.WindowsCommandLine = windowsCmdCommandLine(spec.Executable, p.Command)
	}
	sharedGit := ""
	if boundary != nil {
		sharedGit = boundary.SharedGit
	}
	return Prepared{
		sharedGit:        sharedGit,
		Spec:             spec,
		RequestedRuntime: requestedRuntime,
		Runtime:          runtimeID,
		CWD:              cwd,
		Executable:       executable,
		Argv:             args,
		Release:          release,
	}, nil
}

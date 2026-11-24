// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	. "github.com/petergtz/pegomock/v4"
	"github.com/runatlantis/atlantis/server/core/config/raw"
	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/events"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/events/models/testdata"
	"github.com/runatlantis/atlantis/server/logging"
	"github.com/runatlantis/atlantis/server/metrics/metricstest"
	. "github.com/runatlantis/atlantis/testing"
)

var satisfiedPullReqStatus = models.PullReqStatus{
	ApprovalStatus:  models.ApprovalStatus{IsApproved: true},
	MergeableStatus: models.MergeableStatus{IsMergeable: true},
}

type pullReqStatusCase struct {
	name     string
	trigger  command.Trigger
	cmd      events.CommentCommand
	projects int
	// expOrder is the expected order of events when the status is needed.
	expOrder string
	validate func(*events.DefaultCommandRequirementHandler, string, command.ProjectContext) (string, error)
}

var (
	autoplanPullReqStatusCase = pullReqStatusCase{
		name:     "autoplan",
		trigger:  command.AutoTrigger,
		cmd:      events.CommentCommand{Name: command.Plan},
		projects: 3,
		expOrder: "build fetch pending run run run",
		validate: (*events.DefaultCommandRequirementHandler).ValidatePlanProject,
	}
	planPullReqStatusCase = pullReqStatusCase{
		name:     "plan",
		trigger:  command.CommentTrigger,
		cmd:      events.CommentCommand{Name: command.Plan},
		projects: 3,
		expOrder: "build fetch discard pending run run run",
		validate: (*events.DefaultCommandRequirementHandler).ValidatePlanProject,
	}
	applyPullReqStatusCase = pullReqStatusCase{
		name:     "apply",
		trigger:  command.CommentTrigger,
		cmd:      events.CommentCommand{Name: command.Apply},
		projects: 3,
		expOrder: "build fetch pending run run run",
		validate: (*events.DefaultCommandRequirementHandler).ValidateApplyProject,
	}
	importPullReqStatusCase = pullReqStatusCase{
		name:     "import",
		trigger:  command.CommentTrigger,
		cmd:      events.CommentCommand{Name: command.Import},
		projects: 1,
		expOrder: "build fetch run",
		validate: (*events.DefaultCommandRequirementHandler).ValidateImportProject,
	}
	stateRmPullReqStatusCase = pullReqStatusCase{
		name:     "state rm",
		trigger:  command.CommentTrigger,
		cmd:      events.CommentCommand{Name: command.State, SubName: "rm"},
		projects: 3,
		expOrder: "build fetch run run run",
		validate: (*events.DefaultCommandRequirementHandler).ValidateStateRmProject,
	}
	pullReqStatusCases = []pullReqStatusCase{
		autoplanPullReqStatusCase,
		planPullReqStatusCase,
		applyPullReqStatusCase,
		importPullReqStatusCase,
		stateRmPullReqStatusCase,
	}
)

type pullReqStatusOptions struct {
	// customize changes the last project only.
	customize func(*command.ProjectContext)
	buildErr  error
	fetchErr  error
	livePull  models.PullRequest
}

// run runs the command and returns the order of events, the contexts that the
// projects ran with and the pull request that the status was fetched for.
func (c pullReqStatusCase) run(t *testing.T, opts pullReqStatusOptions) (string, []command.ProjectContext, models.PullRequest) {
	t.Helper()
	vcsClient := setup(t, func(tc *TestConfig) {
		tc.parallelPoolSize = 3
		tc.discardApprovalOnPlan = true
		if opts.livePull.HeadCommit != "" {
			tc.livePullHeadFetcher = staticLivePullHeadFetcher{opts.livePull}
		}
	})
	logger := logging.NewNoopLogger(t)
	pull := models.PullRequest{BaseRepo: testdata.GithubRepo, State: models.OpenPullState, Num: testdata.Pull.Num, HeadCommit: "event-head"}

	var mu sync.Mutex
	var order []string
	var ran []command.ProjectContext
	var fetchedFor models.PullRequest
	record := func(event string) {
		mu.Lock()
		defer mu.Unlock()
		order = append(order, event)
	}

	build := func([]Param) ReturnValues {
		record("build")
		if opts.buildErr != nil {
			return ReturnValues{nil, opts.buildErr}
		}
		var cmds []command.ProjectContext
		for i := range c.projects {
			cmds = append(cmds, command.ProjectContext{
				CommandName:          c.cmd.Name,
				ProjectName:          fmt.Sprintf("project%d", i),
				Workspace:            events.DefaultWorkspace,
				RepoRelDir:           events.DefaultRepoRelDir,
				Pull:                 pull,
				BaseRepo:             pull.BaseRepo,
				Log:                  logger,
				ParallelPlanEnabled:  true,
				ParallelApplyEnabled: true,
			})
		}
		opts.customize(&cmds[len(cmds)-1])
		return ReturnValues{cmds, nil}
	}
	When(projectCommandBuilder.BuildAutoplanCommands(Any[*command.Context]())).Then(build)
	When(projectCommandBuilder.BuildPlanCommands(Any[*command.Context](), Any[*events.CommentCommand]())).Then(build)
	When(projectCommandBuilder.BuildApplyCommands(Any[*command.Context](), Any[*events.CommentCommand]())).Then(build)
	When(projectCommandBuilder.BuildImportCommands(Any[*command.Context](), Any[*events.CommentCommand]())).Then(build)
	When(projectCommandBuilder.BuildStateRmCommands(Any[*command.Context](), Any[*events.CommentCommand]())).Then(build)

	When(pullReqStatusFetcher.FetchPullStatus(Any[logging.SimpleLogging](), Any[models.PullRequest]())).Then(func(args []Param) ReturnValues {
		record("fetch")
		fetchedFor = args[1].(models.PullRequest)
		return ReturnValues{satisfiedPullReqStatus, opts.fetchErr}
	})
	When(vcsClient.DiscardReviews(Any[logging.SimpleLogging](), Any[models.Repo](), Any[models.PullRequest]())).Then(func([]Param) ReturnValues {
		record("discard")
		return ReturnValues{nil}
	})
	When(commitUpdater.UpdateCombined(Any[logging.SimpleLogging](), Any[models.Repo](), Any[models.PullRequest](), Any[models.CommitStatus](), Any[command.Name]())).Then(func(args []Param) ReturnValues {
		if args[3].(models.CommitStatus) == models.PendingCommitStatus {
			record("pending")
		}
		return ReturnValues{nil}
	})

	run := func(args []Param) ReturnValues {
		record("run")
		mu.Lock()
		defer mu.Unlock()
		ran = append(ran, args[0].(command.ProjectContext))
		return ReturnValues{command.ProjectCommandOutput{Failure: "failure"}}
	}
	When(projectCommandRunner.Plan(Any[command.ProjectContext]())).Then(run)
	When(projectCommandRunner.Apply(Any[command.ProjectContext]())).Then(run)
	When(projectCommandRunner.Import(Any[command.ProjectContext]())).Then(run)
	When(projectCommandRunner.StateRm(Any[command.ProjectContext]())).Then(run)

	ctx := &command.Context{
		User:     testdata.User,
		Log:      logger,
		Scope:    metricstest.NewLoggingScope(t, logger, "atlantis"),
		Pull:     pull,
		HeadRepo: testdata.GithubRepo,
		Trigger:  c.trigger,
	}
	switch c.cmd.Name {
	case command.Plan:
		planCommandRunner.Run(ctx, &c.cmd)
	case command.Apply:
		applyCommandRunner.Run(ctx, &c.cmd)
	case command.Import:
		importCommandRunner.Run(ctx, &c.cmd)
	case command.State:
		stateCommandRunner.Run(ctx, &c.cmd)
	}
	return strings.Join(order, " "), ran, fetchedFor
}

type staticLivePullHeadFetcher struct {
	pull models.PullRequest
}

func (f staticLivePullHeadFetcher) GetLivePullHead(command.ProjectContext) (string, error) {
	return f.pull.HeadCommit, nil
}

func (f staticLivePullHeadFetcher) GetLivePullIdentity(command.ProjectContext) (models.PullRequest, error) {
	return f.pull, nil
}

func withRequirements(reqs ...string) func(*command.ProjectContext) {
	return func(ctx *command.ProjectContext) {
		ctx.PlanRequirements = reqs
		ctx.ApplyRequirements = reqs
		ctx.ImportRequirements = reqs
	}
}

func withSteps(steps ...string) func(*command.ProjectContext) {
	return func(ctx *command.ProjectContext) {
		for _, step := range steps {
			ctx.Steps = append(ctx.Steps, valid.Step{StepName: step})
		}
	}
}

func TestPullReqStatus_NotFetchedWhenNotNeeded(t *testing.T) {
	for _, c := range pullReqStatusCases {
		t.Run(c.name, func(t *testing.T) {
			order, ran, _ := c.run(t, pullReqStatusOptions{customize: func(ctx *command.ProjectContext) {
				withRequirements(raw.UnDivergedRequirement, valid.PoliciesPassedCommandReq)(ctx)
				withSteps(raw.InitStepName, raw.PlanStepName)(ctx)
			}})
			Equals(t, strings.Replace(c.expOrder, "fetch ", "", 1), order)
			for _, ctx := range ran {
				Equals(t, models.PullReqStatus{}, ctx.PullReqStatus)
			}
		})
	}
}

// The status must be fetched once, before the pending status and before
// discarding approvals, and reach every project.
func TestPullReqStatus_FetchedOnceInOrderWhenNeeded(t *testing.T) {
	for _, c := range pullReqStatusCases {
		customizations := map[string]func(*command.ProjectContext){
			"requirement": withRequirements(raw.MergeableRequirement),
		}
		if c.cmd.Name == command.Plan || c.cmd.Name == command.Apply {
			customizations["run step"] = withSteps(raw.RunStepName)
		}
		for name, customize := range customizations {
			t.Run(c.name+" "+name, func(t *testing.T) {
				order, ran, _ := c.run(t, pullReqStatusOptions{customize: customize})
				Equals(t, c.expOrder, order)
				Equals(t, c.projects, len(ran))
				for _, ctx := range ran {
					Equals(t, satisfiedPullReqStatus, ctx.PullReqStatus)
				}
			})
		}
	}
}

func TestPullReqStatus_FetchErrorFailsClosed(t *testing.T) {
	for _, c := range pullReqStatusCases {
		for _, req := range []string{raw.ApprovedRequirement, raw.MergeableRequirement} {
			t.Run(c.name+" "+req, func(t *testing.T) {
				order, ran, _ := c.run(t, pullReqStatusOptions{
					customize: withRequirements(req),
					fetchErr:  errors.New("err"),
				})
				Equals(t, c.expOrder, order)
				blocked := 0
				for _, ctx := range ran {
					failure, err := c.validate(&events.DefaultCommandRequirementHandler{}, "", ctx)
					Ok(t, err)
					if failure != "" {
						blocked++
					}
				}
				// Only the last project has the requirement.
				Equals(t, 1, blocked)
			})
		}
	}
}

func TestPullReqStatus_NotFetchedWhenNothingRuns(t *testing.T) {
	for _, c := range pullReqStatusCases {
		for name, buildErr := range map[string]error{
			"build error":       errors.New("err"),
			"ignored directory": events.ErrIgnoredTargetedDir,
		} {
			t.Run(c.name+" "+name, func(t *testing.T) {
				order, ran, _ := c.run(t, pullReqStatusOptions{buildErr: buildErr})
				Assert(t, !strings.Contains(order, "fetch"), "status must not be fetched, got order %q", order)
				Equals(t, 0, len(ran))
			})
		}
	}

	t.Run("import of multiple projects", func(t *testing.T) {
		c := importPullReqStatusCase
		c.projects = 2
		order, _, _ := c.run(t, pullReqStatusOptions{customize: withRequirements(raw.MergeableRequirement)})
		Equals(t, "build", order)
	})
}

func TestPullReqStatus_NotFetchedForPolicyCheck(t *testing.T) {
	setup(t)
	logger := logging.NewNoopLogger(t)
	policyCheck := command.ProjectContext{CommandName: command.PolicyCheck, Log: logger}
	withRequirements(raw.ApprovedRequirement)(&policyCheck)
	withSteps(raw.RunStepName)(&policyCheck)
	When(projectCommandBuilder.BuildAutoplanCommands(Any[*command.Context]())).ThenReturn([]command.ProjectContext{
		{CommandName: command.Plan, Log: logger},
		policyCheck,
	}, nil)
	When(projectCommandRunner.Plan(Any[command.ProjectContext]())).ThenReturn(command.ProjectCommandOutput{PlanSuccess: &models.PlanSuccess{}})
	When(projectCommandRunner.PolicyCheck(Any[command.ProjectContext]())).ThenReturn(command.ProjectCommandOutput{PolicyCheckResults: &models.PolicyCheckResults{}})

	planCommandRunner.Run(&command.Context{
		User:     testdata.User,
		Log:      logger,
		Scope:    metricstest.NewLoggingScope(t, logger, "atlantis"),
		Pull:     models.PullRequest{BaseRepo: testdata.GithubRepo, State: models.OpenPullState, Num: testdata.Pull.Num},
		HeadRepo: testdata.GithubRepo,
		Trigger:  command.AutoTrigger,
	}, &events.CommentCommand{Name: command.Plan})

	pullReqStatusFetcher.VerifyWasCalled(Never()).FetchPullStatus(Any[logging.SimpleLogging](), Any[models.PullRequest]())
	projectCommandRunner.VerifyWasCalledOnce().PolicyCheck(Any[command.ProjectContext]())
}

// The status must be fetched for the pull request that apply refreshed, not for
// the one of the event.
func TestPullReqStatus_ApplyFetchesForLivePullIdentity(t *testing.T) {
	order, _, fetchedFor := applyPullReqStatusCase.run(t, pullReqStatusOptions{
		customize: withRequirements(raw.MergeableRequirement),
		livePull:  models.PullRequest{HeadCommit: "live-head", BaseBranch: "live-base"},
	})
	Equals(t, applyPullReqStatusCase.expOrder, order)
	Equals(t, "live-head", fetchedFor.HeadCommit)
	Equals(t, "live-base", fetchedFor.BaseBranch)
}

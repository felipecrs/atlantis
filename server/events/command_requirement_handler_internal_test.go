// Copyright 2026 The Atlantis Authors
// SPDX-License-Identifier: Apache-2.0

package events

import (
	"errors"
	"slices"
	"testing"

	"github.com/runatlantis/atlantis/server/core/config/raw"
	"github.com/runatlantis/atlantis/server/core/config/valid"
	"github.com/runatlantis/atlantis/server/events/command"
	"github.com/runatlantis/atlantis/server/events/models"
	"github.com/runatlantis/atlantis/server/logging"
	. "github.com/runatlantis/atlantis/testing"
)

func TestNeedsPullReqStatus(t *testing.T) {
	commands := []command.Name{command.Plan, command.Apply, command.Import, command.State, command.PolicyCheck}

	// expIn are the commands that evaluate the list of requirements.
	lists := []struct {
		name  string
		set   func(*command.ProjectContext, []string)
		expIn []command.Name
	}{
		{"plan", func(c *command.ProjectContext, r []string) { c.PlanRequirements = r }, []command.Name{command.Plan}},
		{"apply", func(c *command.ProjectContext, r []string) { c.ApplyRequirements = r }, []command.Name{command.Apply, command.State}},
		{"import", func(c *command.ProjectContext, r []string) { c.ImportRequirements = r }, []command.Name{command.Import, command.State}},
	}
	requirements := map[string]bool{
		raw.ApprovedRequirement:        true,
		raw.MergeableRequirement:       true,
		raw.UnDivergedRequirement:      false,
		valid.PoliciesPassedCommandReq: false,
	}
	steps := map[string]bool{
		raw.RunStepName:         true,
		raw.EnvStepName:         true,
		raw.MultiEnvStepName:    true,
		raw.InitStepName:        false,
		raw.PlanStepName:        false,
		raw.ShowStepName:        false,
		raw.PolicyCheckStepName: false,
		raw.ApplyStepName:       false,
		raw.ImportStepName:      false,
		raw.StateRmStepName:     false,
	}

	check := func(name string, cmd command.ProjectContext, exp bool) {
		t.Run(cmd.CommandName.String()+" "+name, func(t *testing.T) {
			Equals(t, exp, needsPullReqStatus(cmd))
		})
	}

	for _, cmdName := range commands {
		check("without requirements or steps", command.ProjectContext{CommandName: cmdName}, false)
		for _, list := range lists {
			for req, needed := range requirements {
				cmd := command.ProjectContext{CommandName: cmdName}
				list.set(&cmd, []string{raw.UnDivergedRequirement, req})
				check(list.name+" requirement "+req, cmd, needed && slices.Contains(list.expIn, cmdName))
			}
		}
		for step, needed := range steps {
			cmd := command.ProjectContext{
				CommandName: cmdName,
				Steps:       []valid.Step{{StepName: raw.InitStepName}, {StepName: step}},
			}
			check("step "+step, cmd, needed && (cmdName == command.Plan || cmdName == command.Apply))
		}
		check("env step with a value", command.ProjectContext{
			CommandName: cmdName,
			Steps:       []valid.Step{{StepName: raw.EnvStepName, EnvVarName: "A", EnvVarValue: "b"}},
		}, false)
	}
	// When in doubt, fetch.
	check("unknown command", command.ProjectContext{CommandName: command.Version}, true)
}

type stubPullReqStatusFetcher struct {
	status models.PullReqStatus
	err    error
	calls  int
}

func (s *stubPullReqStatusFetcher) FetchPullStatus(logging.SimpleLogging, models.PullRequest) (models.PullReqStatus, error) {
	s.calls++
	return s.status, s.err
}

func TestPopulatePullReqStatus(t *testing.T) {
	satisfied := models.PullReqStatus{
		ApprovalStatus:  models.ApprovalStatus{IsApproved: true},
		MergeableStatus: models.MergeableStatus{IsMergeable: true},
	}
	// A fetcher may return part of the status along with an error.
	approvedOnly := models.PullReqStatus{ApprovalStatus: models.ApprovalStatus{IsApproved: true}}
	unneeded := command.ProjectContext{CommandName: command.Plan}
	needed := command.ProjectContext{CommandName: command.Plan, PlanRequirements: []string{raw.ApprovedRequirement}}

	cases := []struct {
		name     string
		cmds     []command.ProjectContext
		err      error
		expCalls int
		exp      models.PullReqStatus
	}{
		{"no commands", nil, nil, 0, models.PullReqStatus{}},
		{"not needed", []command.ProjectContext{unneeded, unneeded}, nil, 0, models.PullReqStatus{}},
		{"needed by one", []command.ProjectContext{unneeded, needed}, nil, 1, satisfied},
		{"needed by all", []command.ProjectContext{needed, needed, needed}, nil, 1, satisfied},
		{"fetch error", []command.ProjectContext{needed, needed}, errors.New("err"), 1, approvedOnly},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fetcher := &stubPullReqStatusFetcher{status: c.exp, err: c.err}
			// A status left from an earlier phase must not survive.
			ctx := &command.Context{Log: logging.NewNoopLogger(t), PullRequestStatus: satisfied}
			for i := range c.cmds {
				c.cmds[i].PullReqStatus = satisfied
			}

			PopulatePullReqStatus(ctx, fetcher, c.cmds)

			Equals(t, c.expCalls, fetcher.calls)
			Equals(t, c.exp, ctx.PullRequestStatus)
			for _, cmd := range c.cmds {
				Equals(t, c.exp, cmd.PullReqStatus)
			}
		})
	}
}

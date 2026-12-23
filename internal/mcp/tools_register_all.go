// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package mcp

import "github.com/hyper-swe/mtix/internal/service"

// ToolSet holds the services every MCP tool category is built on, plus the
// scoping values the server passes to them. A zero ToolSet registers the
// same tool names with nil services, which is what the documentation guard
// uses to learn the registered names without a project (MTIX-107.42).
type ToolSet struct {
	Node       *service.NodeService
	Background *service.BackgroundService
	Context    *service.ContextService
	Prompt     *service.PromptService
	Dependency *service.DependencyService
	Inbox      *service.InboxService
	// Decision backs the mtix_decision_* tools;
	// nil registers the tool names without a service.
	Decision *service.DecisionService
	Session  *service.SessionService
	Agent    *service.AgentService
	Config   *service.ConfigService
	Sync     SyncWorkflowService
	// MtixDir is the project directory the sync workflow tool reads.
	MtixDir string
	// Primary is the default project prefix for omitted-project queries
	// and creates (MTIX-37.5).
	Primary string
	// Author is the configured identity for node and workflow tools; empty keeps
	// their "mcp" default (MTIX-95.22).
	Author string
	// OnAddressedSend requests a push after an addressed annotation commits
	// (MTIX-112.20.2); nil keeps the tool silent about pushing.
	OnAddressedSend AddressedSendHook
	// OnReplyWindow records the sender's reply window after an annotation sent
	// with await_reply (MTIX-112.20.3); nil makes await_reply a no-op window.
	OnReplyWindow ReplyWindowHook
}

// RegisterAllTools registers every MCP tool category on reg. It is the one
// registration path: the mtix mcp command and the documentation tool-name
// guard both call it, so the guard can never disagree with the server about
// which tools exist (MTIX-107.42).
func RegisterAllTools(reg *ToolRegistry, s ToolSet) {
	RegisterNodeTools(reg, s.Node, WithPrimaryProject(s.Primary), WithAuthor(s.Author))
	RegisterWorkflowTools(reg, s.Node, s.Background,
		WithPrimaryProject(s.Primary), WithAuthor(s.Author))
	RegisterContextTools(reg, s.Context, s.Prompt, WithAddressedSendHook(s.OnAddressedSend), WithReplyWindowHook(s.OnReplyWindow))
	RegisterDepTools(reg, s.Dependency)
	RegisterInboxTools(reg, s.Inbox)
	RegisterDecisionTools(reg, s.Decision, WithAuthor(s.Author))
	RegisterSessionTools(reg, s.Session, s.Agent)
	RegisterAnalyticsTools(reg, s.Node, s.Agent, s.Config)
	RegisterDocsTools(reg)
	RegisterSyncWorkflowTool(reg, s.Sync, s.MtixDir)
}

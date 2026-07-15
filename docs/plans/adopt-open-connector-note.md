# Research note: open-connector for the SaaS tool-access seam

Status: idea, look into later. Not a decision. No ADR yet.
Date logged: 2026-07-14

## What it is

[open-connector](https://github.com/oomol-lab/open-connector) (oomol-lab) is an
open-source auth/OAuth gateway that fronts 1,000+ SaaS providers and exposes ~10,000
prebuilt Actions to agents. Connect a user's app accounts once, keep provider
credentials behind a runtime boundary, let an agent call GitHub/Gmail/Notion/Slack over
MCP, HTTP/OpenAPI, a TypeScript SDK, or the `oo` CLI. TypeScript; runs on Node 22,
Cloudflare Workers, or Fly.io; SQLite/D1 storage.

It is a tool-access / integration layer, not an agent runtime, brain router, or sandbox.

## Why it's interesting here

It fills a slot the current architecture has no first-class block for: a governed catalog
of outbound SaaS tool integrations. Our envelope treats external access as raw egress
(allowlist) plus stored secrets (vault); it has no "1,000 providers with prebuilt OAuth +
actions" layer. That maps directly onto the not-yet-built general (non-coding) execution
path. When the general agent needs to touch Gmail/Slack/Notion, this is a credible
off-the-shelf block instead of something to reimplement.

## Overlap with existing blocks (no collision found)

- vault: conceptual overlap only. It holds third-party SaaS OAuth tokens (a different
  secret class than the executor/provider tokens vault holds). Sits beside vault.
- policy-engine + egress allowlist: complementary layers. It gates per-provider API
  scopes; the allowlist gates raw network egress from the box. Not a substitute.
- audit-trail: it logs provider-action calls; audit-trail is the envelope-wide record.
- armor, exec-sandbox, multi-LLM router, skill-writing loop: no overlap. It assumes the
  agent is trusted to call actions; our model does not, so armor + policy-engine stay in
  front of it.

## The contained requirement (load-bearing constraint)

Preference is a self-hosted, contained deployment, not the OOMOL hosted infra or
Cloudflare-Workers default. Adoption means: run the self-hosted Docker/Fly variant, place
it inside the egress allowlist, and treat its provider tokens as another
independently-revocable secret class. If the contained variant can't stand alone cleanly,
that weakens the case. It's TypeScript / cloud-shaped, which cuts against the
rootless-Podman, self-hosted, token-in-box threat model, so containment is the first thing
to prove out.

## If we pick this up

1. Confirm the fully self-hosted path works with no phone-home to OOMOL and no required
   Cloudflare dependency.
2. Survey alternatives before deciding: Composio, Toolhouse, Arcade.dev, MCP-native
   connector sets. (`deep-research` skill is the tool for this.)
3. Decide build-vs-adopt and write an ADR if adopting.
4. Placement: below armor/policy-engine, beside vault, serving the general
   (non-coding) execution path.

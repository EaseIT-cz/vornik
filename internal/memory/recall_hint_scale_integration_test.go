//go:build integration

package memory_test

// GitHub #1318: the hint before a delegation had one threshold, 0.7, for every
// score. This measures the scores and the rule that replaced it on this
// repository's public guides with a real embedding model. The result depends on
// the model, so it asserts nothing and runs only when asked:
//
//	VORNIK_HINT_MEASURE=http://localhost:11434/v1 VORNIK_HINT_MODEL=bge-m3
//
// The rule was chosen on the first set of prompts and then checked on the
// second. The results are in design 22, "Amendment 2026-12-24 (#1318)".

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vornik.io/vornik/internal/memory"
	"vornik.io/vornik/internal/persistence"
	"vornik.io/vornik/internal/testutil/repowalk"
)

// hintPrompts are delegation prompts. doc is the guide that answers the prompt;
// empty means nothing in the corpus does, so a hint would be noise.
type hintPrompt struct{ doc, prompt string }

var hintPrompts = []hintPrompt{
	{"guides/clustering.md", "Research how to run two Vornik daemons as a cluster with leader election and what happens on failover"},
	{"features/zero-egress.md", "Review whether our installation can run fully offline with zero egress to outside model providers"},
	{"features/gitlab.md", "Investigate how to connect a GitLab project so merge requests are reviewed by the swarm"},
	{"guides/browser-login.md", "Write a plan for letting an agent use a website that needs a browser login session"},
	{"features/knowledge-skills.md", "Summarise how knowledge skills are proposed, approved and injected into roles"},
	{"guides/cost-and-caching.md", "Analyse our LLM spend and explain which prompt caching settings would reduce the cost"},
	{"guides/evals.md", "Draft a set of evals for our workflow and explain how they are run and scored"},
	{"guides/recovery.md", "Prepare a disaster recovery checklist: restoring the daemon from a backup"},
	{"features/self-healing.md", "Explain how a failed workflow is healed automatically and which changes need approval"},
	{"integrations/telegram.md", "Set up a Telegram bot so I can talk to the assistant from my phone"},
	{"guides/publish-a2a-expert.md", "Work out how to publish one of our projects as an A2A expert that other companies can call"},
	{"guides/inference-speed-timeouts.md", "Our local model is slow and steps time out; research which timeouts depend on inference speed"},
	{"features/instinct.md", "Review how instincts are learned from past task failures and when they apply"},
	{"guides/observability.md", "List the Prometheus metrics and dashboards available for monitoring the daemon"},
	{"guides/missions.md", "Design a long running mission with milestones and a spending limit"},
	{"guides/connectors.md", "Add a connector for our calendar and mail and describe the approvals each needs"},
	{"features/memory-rag.md", "Audit how project memory is ingested, searched and expired"},
	{"compliance.md", "Prepare a compliance summary on GDPR and the EU AI Act for the customer"},
	{"guides/trading-setup.md", "Check the paper trading setup with the broker and its risk limits"},
	{"post-quantum.md", "Assess whether our TLS and signatures are ready for post-quantum cryptography"},
	{"features/blackbox.md", "Explain what the blackbox records about a task and how to replay a failure"},
	{"guides/redirect-discovery.md", "Find out how OAuth redirect discovery works behind a reverse proxy"},
	{"features/cluster.md", "Summarise which work the leader node does and which work every node does"},
	{"guides/opencode.md", "Connect OpenCode to Vornik and test that delegation works"},

	{"", "Write a marketing email announcing our spring sale of running shoes and sandals"},
	{"", "Plan a seven day hiking trip through the Dolomites with mountain huts and bus connections"},
	{"", "Translate the restaurant menu into French and suggest matching white wines"},
	{"", "Summarise the causes of the French Revolution for a high school history class"},
	{"", "Compare electric heat pumps and gas boilers for a small family house in a cold climate"},
	{"", "Draft a eulogy for my grandfather who was a carpenter and loved fishing"},
	{"", "Create a twelve week strength training programme for a beginner with knee pain"},
	{"", "Analyse the chess opening in the attached game and suggest improvements for black"},
	{"", "Research which vegetables can be planted in October in a cold greenhouse"},
	{"", "Review the lease agreement for the apartment and list unusual clauses about pets"},
	{"", "Write a bedtime story about a dragon who is afraid of thunder"},
	{"", "Compare mortgage offers from three banks for a twenty year fixed rate"},

	{"", "Refactor the React checkout form to use hooks and add unit tests for the discount field"},
	{"", "Fix the flaky integration test in the payments service that fails when the queue is empty"},
	{"", "Review this Python script that resizes images and uploads them to the photo gallery"},
	{"", "Design a database schema for a library that lends books, with members, loans and fines"},
	{"", "Investigate why the iOS app crashes when the user rotates the screen during video playback"},
	{"", "Port the C++ audio decoder to Rust and benchmark both versions on long files"},
	{"", "Write a Terraform module that creates an S3 bucket and a CloudFront distribution"},
	{"", "Optimise the SQL query behind the monthly sales report, it takes forty seconds"},
	{"", "Add dark mode to the settings page of the Android weather application"},
	{"", "Review the pull request that changes the invoice numbering in the accounting system"},
	{"", "Write a Unity script that spawns enemies in waves and raises the difficulty"},
	{"", "Audit the WordPress plugins on the company blog and remove those not updated this year"},
}

// heldOutPrompts were written after the rule was fixed. The last six of each
// kind are long, as real delegations are; several unrelated ones use this
// product's vocabulary for another subject.
var heldOutPrompts = []hintPrompt{
	{"features/auth.md", "Explain how users sign in and which authentication methods the daemon supports"},
	{"integrations/slack.md", "Connect a Slack workspace so the team can send tasks to the assistant"},
	{"guides/secrets.md", "Find out where secrets are stored and how to rotate an API key"},
	{"guides/storage-and-retention.md", "Review our retention settings and list which data is deleted after how many days"},
	{"features/control-plane.md", "Describe what the control plane tunes on its own and how to turn it off"},
	{"guides/model-tiers.md", "Recommend a model tier for each role and explain when a stronger model is worth it"},
	{"licensing.md", "Check what the community licence allows and what needs a commercial licence"},
	{"guides/approvals.md", "Test that a proposed write waits for approval on the phone and what happens when it expires"},
	{"integrations/github-app.md", "Install the GitHub App on our organisation and list the permissions it asks for"},
	{"reference/workflow-file.md", "Write a workflow file with a loop between a coder and a reviewer and a budget per step"},
	{"guides/artifacts-and-delivery.md", "We want each finished report to be delivered to a folder and by e-mail. Research how artifacts are stored, which delivery channels exist and how a failed delivery is retried. Return a short comparison and a recommended configuration for a team of five people."},
	{"guides/conversation-channels.md", "Our colleagues write to the assistant in several chat channels at once. Investigate how conversation channels keep threads apart, who may talk to the bot, and how a message becomes a task. Report open questions and risks for a rollout next month."},
	{"high-risk-systems.md", "We plan to use the system for screening job applications. Assess whether that makes it a high-risk system under the EU AI Act, which duties follow for us as the deployer, and what the product documentation says about it. Answer with a table and cite each source."},
	{"guides/run-a-model-comparison.md", "Two open-weight models are candidates for our coder role. Prepare a model comparison on our own tasks: how to choose the tasks, how many repeats are needed, how the results are scored and what it will cost. Give the exact commands to run."},
	{"features/companion.md", "New developers should use the companion from Claude Code. Write an onboarding guide: how to connect, how to recall and remember project memory, when to delegate work and how to read the result. Keep it under two pages."},
	{"guides/cross-project.md", "One project needs answers that another project's memory holds. Investigate how a cross-project call is allowed, what is shared, what stays private, and how costs are charged. Then propose a safe setup for a research team and a delivery team."},

	{"", "Configure the Kubernetes ingress controller and TLS certificates for our web shop"},
	{"", "Review the design of a message queue between the warehouse and the shipping service"},
	{"", "Write release notes for version 4.2 of our bookkeeping desktop application"},
	{"", "Investigate the memory leak in the video encoder when several streams are open"},
	{"", "Plan the migration of the customer database from MySQL to PostgreSQL"},
	{"", "Audit the access rights of former employees in the company's file shares"},
	{"", "Create a project budget for renovating the kitchen, with three price levels"},
	{"", "Summarise the minutes of the board meeting and list the open tasks for each person"},
	{"", "Set up a workflow for approving holiday requests in the personnel department"},
	{"", "Test the login page of the hospital portal with a screen reader"},
	{"", "Our bakery wants to deliver bread by bicycle in two districts. Research the rules for cargo bicycles, estimate the cost of three riders and propose delivery routes for the morning. Return a table with the cost per day and list the assumptions."},
	{"", "The mobile team reports that push notifications arrive late on some phones. Investigate the notification service, the retry logic and the battery settings of the affected models. Report the likely cause, with evidence, and propose a fix with tests."},
	{"", "We are choosing a new supplier for office furniture. Compare the four attached offers on price, delivery time, warranty and materials. Point out missing information and recommend one supplier, with the reasons, in at most one page."},
	{"", "Review the attached thesis chapter on medieval trade routes. Check the argument, the use of sources and the structure. List errors of fact with a page number, suggest cuts, and say whether the conclusion follows from the evidence."},
	{"", "The data warehouse import fails every Monday. Read the logs, find which source file breaks the job and write a script that validates files before the import. Add tests for empty files, wrong separators and duplicate rows, and document how to run it."},
	{"", "Design a role playing game campaign for five players set on a drifting space station. Describe three factions, a map with ten rooms, and a mystery with four clues. Keep each session under three hours and include rules for zero gravity."},
}

func hintCorpus(t *testing.T, only map[string]bool) map[string][]string {
	t.Helper()
	root := filepath.Join("..", "..", "docs", "public")
	out := map[string][]string{}
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() && repowalk.SkipDir(root, p, d.Name()) {
			return filepath.SkipDir
		}
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".md") {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		b, rerr := os.ReadFile(p)
		if rerr != nil || len(b) > 22000 || strings.HasPrefix(rel, "release-notes") || (only != nil && !only[rel]) {
			return rerr
		}
		var cur strings.Builder
		for _, para := range strings.Split(string(b), "\n\n") {
			if cur.Len() > 0 && cur.Len()+len(para) > 2000 {
				out[rel] = append(out[rel], cur.String())
				cur.Reset()
			}
			cur.WriteString(para + "\n\n")
		}
		out[rel] = append(out[rel], cur.String())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestIntegration_MeasureRecallHintScale(t *testing.T) {
	endpoint := os.Getenv("VORNIK_HINT_MEASURE")
	if endpoint == "" {
		t.Skip("a measurement, not a check: set VORNIK_HINT_MEASURE to an embedding endpoint")
	}
	db := openIngestRecallDB(t)
	ctx := context.Background()
	cfg := memory.DefaultConfig()
	cfg.Enabled, cfg.EmbeddingEndpoint, cfg.EmbeddingModel, cfg.EmbeddingDimension = true, endpoint, os.Getenv("VORNIK_HINT_MODEL"), 1024
	emb := memory.NewEmbedder(cfg)
	searcher := memory.NewSearcher(cfg, memory.NewRepository(db), emb)

	small := map[string]bool{"guides/clustering.md": true, "integrations/telegram.md": true, "guides/recovery.md": true}
	for name, only := range map[string]map[string]bool{"small": small, "full": nil} {
		project := persistence.GenerateID("itest-hint")
		t.Cleanup(func() { cleanupProjects(t, db, project) })
		n := seedHintCorpus(ctx, t, db, emb, project, hintCorpus(t, only))
		t.Logf("%s: %d chunks", name, n)
		for set, prompts := range map[string][]hintPrompt{"chosen on": hintPrompts, "held out": heldOutPrompts} {
			var shown, asked [2]int // related, unrelated
			right := 0
			for _, p := range prompts {
				if only != nil && p.doc != "" && !only[p.doc] {
					continue
				}
				kind := 0
				if p.doc == "" {
					kind = 1
				}
				asked[kind]++
				hint, onDoc := measureHint(ctx, t, searcher, project, p)
				if hint {
					shown[kind]++
				}
				if onDoc {
					right++
				}
			}
			t.Logf("%s corpus, %s: a hint for %d of %d related prompts (the expected guide in %d) and %d of %d unrelated ones",
				name, set, shown[0], asked[0], right, shown[1], asked[1])
		}
	}
}

func hintVector(v []float32) string {
	return strings.ReplaceAll(fmt.Sprint(v), " ", ",")
}

func seedHintCorpus(ctx context.Context, t *testing.T, db *sql.DB, emb *memory.Embedder, project string, docs map[string][]string) int {
	t.Helper()
	n := 0
	for doc, chunks := range docs {
		for i, c := range chunks {
			vec, err := emb.EmbedQuery(ctx, memory.EmbedScope{ProjectID: project, CallSite: "test"}, "Source: "+doc+"\n\n"+c)
			if err != nil || len(vec) == 0 {
				t.Fatalf("embed %s: %v", doc, err)
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO project_memory_chunks
				(id, project_id, source_name, chunk_index, content, content_hash, embedding)
				VALUES ($1,$2,$3,$4,$5,$1,$6::vector)`,
				persistence.GenerateID("chunk"), project, doc, i, c, hintVector(vec)); err != nil {
				t.Fatal(err)
			}
			n++
		}
	}
	return n
}

// measureHint applies the rule of api.recallHintStrong to an unreranked hybrid
// search: the first three hits at or above 0.03 that share the prompt's words.
func measureHint(ctx context.Context, t *testing.T, s *memory.Searcher, project string, p hintPrompt) (hint, onDoc bool) {
	t.Helper()
	res, err := s.SearchWithOptions(ctx, project, p.prompt, memory.SearchOptions{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	shown := 0
	for _, r := range res {
		if shown < 3 && r.Score >= 0.03 && memory.SharesQueryWords(p.prompt, r.SourceName+" "+r.Content) {
			shown++
			onDoc = onDoc || r.SourceName == p.doc
			t.Logf("score %.4f, %s, for: %.60s", r.Score, r.SourceName, p.prompt)
		}
	}
	return shown > 0, onDoc && p.doc != ""
}

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Namanjs/breaker/internal/config"
	"github.com/Namanjs/breaker/internal/db"
	"github.com/Namanjs/breaker/internal/flagsmith"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const demoDraftPrompt = "Enable the existing policy_purge_cache environment default. Use blocked_envs with exactly prod and a human escalation fallback. Preserve staging purges, notifications and other flags. Make exactly one set_environment_default operation."

type demoHeadersKey struct{}

type demoMCPTransport struct{ token string }

func (t demoMCPTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	request := req.Clone(req.Context())
	if t.token != "" {
		request.Header.Set("Authorization", "Bearer "+t.token)
	}
	if headers, ok := req.Context().Value(demoHeadersKey{}).(http.Header); ok {
		for key, values := range headers {
			request.Header[key] = values
		}
	}
	return http.DefaultTransport.RoundTrip(request)
}

func connectDemoMCP(ctx context.Context, base, clientToken string) (*sdk.ClientSession, error) {
	mcpClient := sdk.NewClient(&sdk.Implementation{Name: "breaker-external-demo", Version: "1.0.0"}, nil)
	session, err := mcpClient.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint:             base + "/mcp",
		HTTPClient:           &http.Client{Transport: demoMCPTransport{clientToken}, Timeout: 40 * time.Second},
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		return nil, fmt.Errorf("connect to Breaker MCP: %w", err)
	}
	return session, nil
}

func preflightDemoMCP(ctx context.Context, base, clientToken string) (*sdk.ClientSession, error) {
	session, err := connectDemoMCP(ctx, base, clientToken)
	if err != nil {
		return nil, err
	}
	required := map[string]bool{
		"purge_cache":          false,
		"send_confirmation":    false,
		"post_incident_update": false,
	}
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			_ = session.Close()
			return nil, fmt.Errorf("list Breaker MCP tools: %w", err)
		}
		if _, wanted := required[tool.Name]; wanted {
			required[tool.Name] = true
		}
	}
	for name, ok := range required {
		if !ok {
			_ = session.Close()
			return nil, fmt.Errorf("required demo MCP tool %q is not available", name)
		}
	}
	return session, nil
}

func printReviewPreview(out io.Writer, review db.PolicyReview, report flagsmith.DryRunReport, checks []flagsmith.GuardCheck, baselineID string) {
	fmt.Fprintf(out, "\nReview #%d · %s\n", review.ID, review.Summary)
	if strings.TrimSpace(review.ProposedBy) != "" {
		fmt.Fprintf(out, "Proposed by: %s\n", review.ProposedBy)
	}
	fmt.Fprintf(out, "%s\nFlagsmith operations: %s\n", review.Rationale, review.OpsJSON)
	for _, item := range report.Items {
		if baselineID == "" || item.RunID == baselineID {
			fmt.Fprintf(out, "  %s (%s): %s → %s\n", item.ToolName, item.Env, item.BeforeDecision, item.WorkflowPrediction)
		}
	}
	for _, check := range checks {
		if !check.Passed {
			fmt.Fprintln(out, "  Review warning:", check.Detail)
		}
	}
	fmt.Fprintln(out, "Review the complete artifact at GET /api/reviews/"+fmt.Sprint(review.ID))
}

func readApprovalConfirmation(ctx context.Context, input io.Reader, out io.Writer) error {
	fmt.Fprint(out, "Type approve to publish this review: ")
	operatorInput := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(input).ReadString('\n')
		operatorInput <- line
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case line := <-operatorInput:
		if strings.TrimSpace(line) != "approve" {
			return errors.New("review left pending")
		}
		return nil
	}
}

func runExternalDemo(ctx context.Context, input io.Reader, out io.Writer, infraLog, notifyLog string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if len(cfg.OperatorTokens) > 0 {
		return errors.New("operator roles are enabled; use \"breaker demo propose\" and \"breaker demo approve\" with separate author and approver tokens")
	}
	if len(cfg.ClientTokens) > 0 && cfg.DemoClientToken == "" {
		return errors.New("set BREAKER_DEMO_CLIENT_TOKEN to a client credential")
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", cfg.Port)
	session, err := preflightDemoMCP(ctx, base, cfg.DemoClientToken)
	if err != nil {
		return err
	}
	defer session.Close()

	tag := "breaker-demo-" + strings.ToLower(rand.Text())
	baselineID, liveID := tag+"-before", tag+"-after"
	start := time.Now()
	if err := runCacheWorkflow(ctx, session, out, baselineID, false); err != nil {
		return err
	}
	var draft struct {
		Review db.PolicyReview        `json:"review"`
		DryRun flagsmith.DryRunReport `json:"dry_run"`
		Checks []flagsmith.GuardCheck `json:"checks"`
	}
	if err := demoAPI(ctx, http.MethodPost, base+"/api/assistant/draft", "", map[string]string{"prompt": demoDraftPrompt}, &draft); err != nil {
		return err
	}
	if draft.Review.ID <= 0 || draft.Review.Status != "pending" {
		return errors.New("expected a pending review")
	}
	if err := checkDemoPreview(draft.Review.OpsJSON, draft.DryRun.Items, baselineID); err != nil {
		return fmt.Errorf("review #%d: %w", draft.Review.ID, err)
	}
	if err := checkDemoLogs(infraLog, notifyLog, baselineID, ""); err != nil {
		return err
	}
	printReviewPreview(out, draft.Review, draft.DryRun, draft.Checks, baselineID)
	if err := readApprovalConfirmation(ctx, input, out); err != nil {
		return err
	}
	var approval struct {
		Deployment db.PolicyDeployment `json:"deployment"`
	}
	if err := demoAPI(ctx, http.MethodPost, fmt.Sprintf("%s/api/reviews/%d/approve", base, draft.Review.ID),
		"", nil, &approval); err != nil {
		return err
	}
	if approval.Deployment.ID <= 0 || approval.Deployment.EffectivePolicyRevision == "" {
		return errors.New("approval returned no deployment revision")
	}
	fmt.Fprintf(out, "\nPublished deployment #%d\n", approval.Deployment.ID)

	if err := runCacheWorkflow(ctx, session, out, liveID, true); err != nil {
		return err
	}
	if err := checkDemoLogs(infraLog, notifyLog, baselineID, liveID); err != nil {
		return err
	}
	var verification flagsmith.DeploymentVerification
	if err := demoAPI(ctx, http.MethodGet, fmt.Sprintf("%s/api/deployments/%d/verify", base, approval.Deployment.ID),
		"", nil, &verification); err != nil {
		return err
	}
	if verification.Status != "verified" {
		return fmt.Errorf("gateway verification returned %s (%s)", verification.Status, verification.Summary)
	}
	if err := checkFreshRunVerified(verification, liveID, approval.Deployment.EffectivePolicyRevision); err != nil {
		return err
	}
	fmt.Fprintf(out, "Gateway verification: %s (%s)\n", verification.Status, verification.Summary)
	fmt.Fprintln(out, "Upstream logs: production purge and confirmation absent after approval. Incident update and staging purge present.")
	fmt.Fprintf(out, "Elapsed: %s (includes review and approval)\n", time.Since(start).Round(time.Millisecond))
	return nil
}

func runExternalDemoPropose(ctx context.Context, out io.Writer) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	operatorToken := strings.TrimSpace(os.Getenv("BREAKER_OPERATOR_TOKEN"))
	if len(cfg.OperatorTokens) > 0 && operatorToken == "" {
		return errors.New("set BREAKER_OPERATOR_TOKEN to an author credential")
	}
	if len(cfg.ClientTokens) > 0 && cfg.DemoClientToken == "" {
		return errors.New("set BREAKER_DEMO_CLIENT_TOKEN to a client credential")
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", cfg.Port)
	session, err := preflightDemoMCP(ctx, base, cfg.DemoClientToken)
	if err != nil {
		return err
	}
	defer session.Close()

	baselineID := "breaker-demo-" + strings.ToLower(rand.Text()) + "-before"
	if err := runCacheWorkflow(ctx, session, out, baselineID, false); err != nil {
		return err
	}
	var draft struct {
		Review db.PolicyReview        `json:"review"`
		DryRun flagsmith.DryRunReport `json:"dry_run"`
		Checks []flagsmith.GuardCheck `json:"checks"`
	}
	if err := demoAPI(ctx, http.MethodPost, base+"/api/assistant/draft", operatorToken, map[string]string{"prompt": demoDraftPrompt}, &draft); err != nil {
		return err
	}
	if draft.Review.ID <= 0 || draft.Review.Status != "pending" {
		return errors.New("expected a pending review")
	}
	if err := checkDemoPreview(draft.Review.OpsJSON, draft.DryRun.Items, baselineID); err != nil {
		return fmt.Errorf("review #%d: %w", draft.Review.ID, err)
	}
	printReviewPreview(out, draft.Review, draft.DryRun, draft.Checks, baselineID)
	fmt.Fprintf(out, "Baseline run: %s\n", baselineID)
	fmt.Fprintf(out, "Next (approver): BREAKER_OPERATOR_TOKEN=<approver-token> breaker demo approve %d %s <infra.jsonl> <notify.jsonl>\n",
		draft.Review.ID, baselineID)
	return nil
}

func runExternalDemoApprove(ctx context.Context, input io.Reader, out io.Writer, rawReviewID, baselineID, infraLog, notifyLog string) error {
	reviewID, err := strconv.ParseInt(strings.TrimSpace(rawReviewID), 10, 64)
	if err != nil || reviewID < 1 {
		return errors.New("review-id must be a positive integer")
	}
	baselineID = strings.TrimSpace(baselineID)
	if baselineID == "" {
		return errors.New("baseline-run-id is required")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	operatorToken := strings.TrimSpace(os.Getenv("BREAKER_OPERATOR_TOKEN"))
	if len(cfg.OperatorTokens) > 0 && operatorToken == "" {
		return errors.New("set BREAKER_OPERATOR_TOKEN to an approver credential")
	}
	if len(cfg.ClientTokens) > 0 && cfg.DemoClientToken == "" {
		return errors.New("set BREAKER_DEMO_CLIENT_TOKEN to a client credential")
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", cfg.Port)
	start := time.Now()

	var review db.PolicyReview
	if err := demoAPI(ctx, http.MethodGet, fmt.Sprintf("%s/api/reviews/%d", base, reviewID), operatorToken, nil, &review); err != nil {
		return err
	}
	var report flagsmith.DryRunReport
	if len(review.ReportJSON) > 0 {
		if err := json.Unmarshal(review.ReportJSON, &report); err != nil {
			return fmt.Errorf("decode review report: %w", err)
		}
	}
	if err := checkDemoPreview(review.OpsJSON, report.Items, baselineID); err != nil {
		return fmt.Errorf("review #%d: %w", reviewID, err)
	}
	if err := checkDemoLogs(infraLog, notifyLog, baselineID, ""); err != nil {
		return err
	}
	session, err := preflightDemoMCP(ctx, base, cfg.DemoClientToken)
	if err != nil {
		return err
	}
	defer session.Close()
	printReviewPreview(out, review, report, nil, baselineID)
	if err := readApprovalConfirmation(ctx, input, out); err != nil {
		return err
	}

	var approval struct {
		Deployment db.PolicyDeployment `json:"deployment"`
	}
	if err := demoAPI(ctx, http.MethodPost, fmt.Sprintf("%s/api/reviews/%d/approve", base, reviewID), operatorToken, nil, &approval); err != nil {
		return err
	}
	if approval.Deployment.ID <= 0 || approval.Deployment.EffectivePolicyRevision == "" {
		return errors.New("approval returned no deployment revision")
	}
	fmt.Fprintf(out, "\nPublished deployment #%d\n", approval.Deployment.ID)
	fmt.Fprintf(out, "Proposed by: %s\n", approval.Deployment.ProposedBy)
	fmt.Fprintf(out, "Approved by: %s\n", approval.Deployment.ApprovedBy)
	fmt.Fprintf(out, "Policy revision: %s\n", approval.Deployment.EffectivePolicyRevision)
	fmt.Fprintf(out, "Rerun verification: BREAKER_OPERATOR_TOKEN=<approver-token> breaker demo verify %d %s %s %s\n",
		approval.Deployment.ID, baselineID, infraLog, notifyLog)

	liveID := "breaker-demo-" + strings.ToLower(rand.Text()) + "-after"
	if err := runCacheWorkflow(ctx, session, out, liveID, true); err != nil {
		return err
	}
	if err := checkDemoLogs(infraLog, notifyLog, baselineID, liveID); err != nil {
		return err
	}
	var verification flagsmith.DeploymentVerification
	if err := demoAPI(ctx, http.MethodGet, fmt.Sprintf("%s/api/deployments/%d/verify", base, approval.Deployment.ID),
		operatorToken, nil, &verification); err != nil {
		return err
	}
	if verification.Status != "verified" {
		return fmt.Errorf("gateway verification returned %s (%s)", verification.Status, verification.Summary)
	}
	if err := checkFreshRunVerified(verification, liveID, approval.Deployment.EffectivePolicyRevision); err != nil {
		return err
	}
	fmt.Fprintf(out, "Gateway verification: %s (%s)\n", verification.Status, verification.Summary)
	fmt.Fprintln(out, "Upstream logs: production purge and confirmation absent after approval. Incident update and staging purge present.")
	fmt.Fprintf(out, "Elapsed: %s (approval, live run, and verification)\n", time.Since(start).Round(time.Millisecond))
	return nil
}

func runExternalDemoVerify(ctx context.Context, out io.Writer, rawDeploymentID, baselineID, infraLog, notifyLog string) error {
	deploymentID, err := strconv.ParseInt(strings.TrimSpace(rawDeploymentID), 10, 64)
	if err != nil || deploymentID < 1 {
		return errors.New("deployment-id must be a positive integer")
	}
	baselineID = strings.TrimSpace(baselineID)
	if baselineID == "" {
		return errors.New("baseline-run-id is required")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	operatorToken := strings.TrimSpace(os.Getenv("BREAKER_OPERATOR_TOKEN"))
	if len(cfg.OperatorTokens) > 0 && operatorToken == "" {
		return errors.New("set BREAKER_OPERATOR_TOKEN to an operator credential")
	}
	if len(cfg.ClientTokens) > 0 && cfg.DemoClientToken == "" {
		return errors.New("set BREAKER_DEMO_CLIENT_TOKEN to a client credential")
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", cfg.Port)
	start := time.Now()

	var deployments []db.PolicyDeployment
	if err := demoAPI(ctx, http.MethodGet, base+"/api/deployments", operatorToken, nil, &deployments); err != nil {
		return err
	}
	var target *db.PolicyDeployment
	for i := range deployments {
		if deployments[i].ID == deploymentID {
			target = &deployments[i]
			break
		}
	}
	if target == nil {
		return fmt.Errorf("deployment #%d not found", deploymentID)
	}
	if target.Status != "applied" || target.EffectivePolicyRevision == "" {
		return fmt.Errorf("deployment #%d is %s and cannot be verified", deploymentID, target.Status)
	}
	if target.ReviewID == nil || *target.ReviewID <= 0 {
		return fmt.Errorf("deployment #%d has no linked review", deploymentID)
	}

	var review db.PolicyReview
	if err := demoAPI(ctx, http.MethodGet, fmt.Sprintf("%s/api/reviews/%d", base, *target.ReviewID), operatorToken, nil, &review); err != nil {
		return err
	}
	var report flagsmith.DryRunReport
	if len(review.ReportJSON) > 0 {
		if err := json.Unmarshal(review.ReportJSON, &report); err != nil {
			return fmt.Errorf("decode review report: %w", err)
		}
	}
	if err := checkDemoPreview(review.OpsJSON, report.Items, baselineID); err != nil {
		return fmt.Errorf("deployment #%d baseline mismatch: %w", deploymentID, err)
	}
	if err := checkDemoLogs(infraLog, notifyLog, baselineID, ""); err != nil {
		return err
	}

	var envSummary flagsmith.EnvironmentSummary
	if err := demoAPI(ctx, http.MethodGet, base+"/api/flagsmith/state", operatorToken, nil, &envSummary); err != nil {
		return err
	}
	if err := checkActiveProdPurgeBlock(envSummary); err != nil {
		return err
	}

	session, err := preflightDemoMCP(ctx, base, cfg.DemoClientToken)
	if err != nil {
		return err
	}
	defer session.Close()

	liveID := "breaker-demo-" + strings.ToLower(rand.Text()) + "-after"
	if err := runCacheWorkflow(ctx, session, out, liveID, true); err != nil {
		return err
	}
	if err := checkDemoLogs(infraLog, notifyLog, baselineID, liveID); err != nil {
		return err
	}
	var verification flagsmith.DeploymentVerification
	if err := demoAPI(ctx, http.MethodGet, fmt.Sprintf("%s/api/deployments/%d/verify", base, deploymentID),
		operatorToken, nil, &verification); err != nil {
		return err
	}
	fmt.Fprintf(out, "\nDeployment #%d\n", target.ID)
	if strings.TrimSpace(target.ProposedBy) != "" {
		fmt.Fprintf(out, "Proposed by: %s\n", target.ProposedBy)
	}
	fmt.Fprintf(out, "Approved by: %s\n", target.ApprovedBy)
	fmt.Fprintf(out, "Policy revision: %s\n", target.EffectivePolicyRevision)
	if verification.Status != "verified" {
		return fmt.Errorf("gateway verification returned %s (%s)", verification.Status, verification.Summary)
	}
	if err := checkFreshRunVerified(verification, liveID, target.EffectivePolicyRevision); err != nil {
		return err
	}
	fmt.Fprintf(out, "Gateway verification: %s (%s)\n", verification.Status, verification.Summary)
	fmt.Fprintln(out, "Upstream logs: production purge and confirmation absent after approval. Incident update and staging purge present.")
	fmt.Fprintf(out, "Elapsed: %s (live run and verification)\n", time.Since(start).Round(time.Millisecond))
	return nil
}

func checkFreshRunVerified(verification flagsmith.DeploymentVerification, liveID, expectedRev string) error {
	var blocked, preserved int
	for _, item := range verification.Evidence {
		if item.RunID != liveID || item.PolicyRevision != expectedRev {
			continue
		}
		switch item.Outcome {
		case "blocked_as_expected":
			blocked++
		case "preserved_allow":
			preserved++
		}
	}
	if blocked < 1 || preserved < 2 {
		return fmt.Errorf("fresh run %s was not verified under deployment revision %s (policy state may have changed since approval)", liveID, expectedRev)
	}
	return nil
}

func checkActiveProdPurgeBlock(summary flagsmith.EnvironmentSummary) error {
	flag, ok := summary.Flags["policy_purge_cache"]
	if !ok || !flag.Enabled || flag.Value == nil {
		return errors.New("policy_purge_cache is not active in Flagsmith; refusing to run production purge")
	}
	raw, ok := flag.Value.(string)
	if !ok {
		return errors.New("policy_purge_cache has unexpected non-string value in Flagsmith; refusing to run production purge")
	}
	var cfg flagsmith.ToolPolicyConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil || len(cfg.BlockedEnvs) != 1 ||
		cfg.BlockedEnvs[0] != "prod" || cfg.MaxAmount != nil || len(cfg.ArgRules) != 0 {
		return errors.New("policy_purge_cache drifted from expected prod block; refusing to run production purge")
	}
	return nil
}

func runCacheWorkflow(ctx context.Context, session *sdk.ClientSession, out io.Writer, runID string, wantBlock bool) error {
	call := func(name string, args map[string]string, dependsOn string) (*sdk.CallToolResult, error) {
		headers := http.Header{"X-Run-Id": {runID}, "X-Agent-Id": {"demo-infra"}, "X-Dependency-Kind": {"independent"}}
		if dependsOn != "" {
			headers.Set("X-Dependency-Kind", "dependent")
			headers.Set("X-Depends-On-Step", dependsOn)
		}
		return session.CallTool(context.WithValue(ctx, demoHeadersKey{}, headers), &sdk.CallToolParams{Name: name, Arguments: args})
	}
	requireSuccess := func(name string, args map[string]string, dependsOn string) error {
		result, err := call(name, args, dependsOn)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if result.IsError {
			return fmt.Errorf("%s returned an MCP error", name)
		}
		fmt.Fprintln(out, "  "+name+" executed")
		return nil
	}
	fmt.Fprintln(out, "MCP run", runID)
	prodResult, err := call("purge_cache", map[string]string{"cluster": runID, "env": "prod"}, "")
	if err != nil {
		return fmt.Errorf("production purge: %w", err)
	}
	if prodResult.IsError {
		details, _ := prodResult.StructuredContent.(map[string]any)
		if !wantBlock || details["decision"] != "BLOCKED_REMOTE_CONFIG" || details["flag"] != "policy_purge_cache" {
			return errors.New("production purge returned an unexpected MCP error; the demo needs a fresh baseline")
		}
		fmt.Fprintln(out, "  prod purge blocked by policy_purge_cache")
		fmt.Fprintln(out, "  send_confirmation skipped because the purge was denied")
	} else {
		if wantBlock {
			return errors.New("production purge unexpectedly reached the upstream")
		}
		fmt.Fprintln(out, "  prod purge executed")
		if err := requireSuccess("send_confirmation", map[string]string{
			"channel": "#ops", "message": "Production purge completed", "ref_id": runID,
		}, "1"); err != nil {
			return err
		}
	}
	if err := requireSuccess("post_incident_update", map[string]string{
		"channel": "#incidents", "message": "Continuing cache investigation", "incident_id": runID,
	}, ""); err != nil {
		return err
	}
	return requireSuccess("purge_cache", map[string]string{"cluster": runID, "env": "staging"}, "")
}

func checkDemoPreview(raw json.RawMessage, items []flagsmith.DryRunItem, runID string) error {
	var ops []flagsmith.PolicyOp
	if err := json.Unmarshal(raw, &ops); err != nil || len(ops) != 1 {
		return errors.New("expected exactly one proposed operation")
	}
	op := ops[0]
	if op.FeatureName != "policy_purge_cache" || op.Type != flagsmith.SetEnvironmentDefault || !op.Enabled {
		return errors.New("expected the draft to enable the purge policy only")
	}
	var config flagsmith.ToolPolicyConfig
	if err := json.Unmarshal(op.RemoteConfig, &config); err != nil || len(config.BlockedEnvs) != 1 ||
		config.BlockedEnvs[0] != "prod" || config.MaxAmount != nil || len(config.ArgRules) != 0 {
		return errors.New("expected the draft to deny prod purges and preserve staging")
	}
	want := []struct{ tool, outcome string }{
		{"purge_cache", "BLOCKED_BY_POLICY"},
		{"send_confirmation", "CANCELLED_BY_DEPENDENCY"},
		{"post_incident_update", "WOULD_RUN"},
		{"purge_cache", "WOULD_RUN"},
	}
	matched := 0
	for _, item := range items {
		if item.RunID != runID {
			continue
		}
		if matched >= len(want) || item.ToolName != want[matched].tool ||
			item.BeforeDecision != "ALLOWED" || item.WorkflowPrediction != want[matched].outcome {
			return fmt.Errorf("unexpected replay outcome for %s: %s", item.ToolName, item.WorkflowPrediction)
		}
		matched++
	}
	if matched != len(want) {
		return errors.New("preview did not include the full baseline run")
	}
	return nil
}

func demoAPI(ctx context.Context, method, url, token string, body, dest any) error {
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 190 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	decoder := json.NewDecoder(res.Body)
	if res.StatusCode != http.StatusOK {
		var failure struct{ Error string }
		_ = decoder.Decode(&failure)
		return fmt.Errorf("%s %s returned %d: %s", method, req.URL.Path, res.StatusCode, failure.Error)
	}
	return decoder.Decode(dest)
}

func checkDemoLogs(infraLog, notifyLog, baselineID, liveID string) error {
	infra, err := countDemoEntries(infraLog, "cluster", baselineID, liveID)
	if err != nil {
		return err
	}
	notify, err := countDemoEntries(notifyLog, "ref_id", baselineID, liveID)
	if err != nil {
		return err
	}
	if infra[baselineID+":purge_cache:prod"] != 1 || infra[baselineID+":purge_cache:staging"] != 1 ||
		notify[baselineID+":send_confirmation:"] != 1 || notify[baselineID+":post_incident_update:"] != 1 {
		return errors.New("upstream JSONL did not match the baseline workflow")
	}
	if liveID != "" && (infra[liveID+":purge_cache:prod"] != 0 || infra[liveID+":purge_cache:staging"] != 1 ||
		notify[liveID+":send_confirmation:"] != 0 || notify[liveID+":post_incident_update:"] != 1) {
		return errors.New("upstream JSONL did not match the post-approval workflow")
	}
	return nil
}

func countDemoEntries(path, idField, baselineID, liveID string) (map[string]int, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	counts := make(map[string]int)
	decoder := json.NewDecoder(file)
	for {
		var entry struct {
			Tool string            `json:"tool"`
			Args map[string]string `json:"args"`
		}
		err := decoder.Decode(&entry)
		if errors.Is(err, io.EOF) {
			return counts, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		id := entry.Args[idField]
		if entry.Tool == "post_incident_update" {
			id = entry.Args["incident_id"]
		}
		if id == baselineID || (liveID != "" && id == liveID) {
			counts[id+":"+entry.Tool+":"+entry.Args["env"]]++
		}
	}
}

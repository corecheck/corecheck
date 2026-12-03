package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/aws/session"
	"github.com/corecheck/corecheck/internal/config"
	"github.com/corecheck/corecheck/internal/db"
	"github.com/corecheck/corecheck/internal/logger"
	"github.com/corecheck/corecheck/internal/types"
	"github.com/google/go-github/v57/github"

	"github.com/aws/aws-sdk-go/service/sfn"
	"golang.org/x/oauth2"
	"gorm.io/gorm"
)

var (
	cfg          = Config{}
	log          = logger.New()
	stateMachine *sfn.SFN
)

type StateMachineInput struct {
	Params types.JobParams `json:"params"`
}

func startMasterCoverageExecution(report *db.CoverageReport, commit string) error {
	params := StateMachineInput{
		Params: types.JobParams{
			Commit:     commit,
			IsMaster:   "true",
			PRNumber:   "0",
			BaseCommit: commit,
		},
	}
	paramsJSON, err := json.Marshal(params)
	if err != nil {
		log.Error(err)
		return err
	}

	execution, err := stateMachine.StartExecution(&sfn.StartExecutionInput{
		StateMachineArn: aws.String(cfg.StateMachineARN),
		Input:           aws.String(string(paramsJSON)),
	})
	if err != nil {
		log.Error(err)
		return err
	}

	err = db.UpdateCoverageReportTrace(report.ID, aws.StringValue(execution.ExecutionArn), "")
	if err != nil {
		log.Errorf("Error updating coverage report trace: %s", err)
		return err
	}

	return nil
}

func startMasterFuzzCoverageExecution(report *db.CoverageReport, commit string) error {
	params := StateMachineInput{
		Params: types.JobParams{
			Commit:     commit,
			IsMaster:   "true",
			IsFuzz:     "true",
			PRNumber:   "0",
			BaseCommit: commit,
		},
	}
	paramsJSON, err := json.Marshal(params)
	if err != nil {
		log.Error(err)
		return err
	}

	execution, err := stateMachine.StartExecution(&sfn.StartExecutionInput{
		StateMachineArn: aws.String(cfg.FuzzMachineARN),
		Input:           aws.String(string(paramsJSON)),
	})
	if err != nil {
		log.Error(err)
		return err
	}

	err = db.UpdateCoverageReportTrace(report.ID, aws.StringValue(execution.ExecutionArn), "")
	if err != nil {
		log.Errorf("Error updating fuzz coverage report trace: %s", err)
		return err
	}

	return nil
}

func fuzzCoverageDue(report *db.CoverageReport) bool {
	age := time.Since(report.CreatedAt)
	switch report.Status {
	case db.COVERAGE_REPORT_STATUS_PENDING:
		// No execution means StartExecution never succeeded, so nothing is running for this row.
		if report.StepFunctionExecutionARN == "" {
			return true
		}
		return age > 5*time.Hour
	case db.COVERAGE_REPORT_STATUS_FAILURE:
		return age > time.Hour
	}

	return age > 24*time.Hour
}

func checkMasterFuzzCoverage(c *github.Client) error {
	log.Info("Checking master fuzz coverage...")
	master, _, err := c.Repositories.GetBranch(context.Background(), "bitcoin", "bitcoin", "master", 0)
	if err != nil {
		log.Error(err)
		return err
	}

	commit := master.GetCommit().GetSHA()
	log.Debug("Latest commit: %s", commit)

	newest, err := db.GetNewestMasterFuzzCoverageReport()
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		log.Error(err)
		return err
	}
	if err == nil && !fuzzCoverageDue(newest) {
		log.Infof("Fuzz coverage for %s is not due yet", newest.Commit)
		return nil
	}

	report, err := db.GetCoverageReportByCommitMasterFuzz(commit)
	if err == nil {
		if report.Status == db.COVERAGE_REPORT_STATUS_SUCCESS && report.GeneratedAt != nil {
			log.Info("Master has fuzz coverage for latest commit")
			return nil
		}

		log.Info("Queueing fuzz coverage for latest commit")
		return startMasterFuzzCoverageExecution(report, commit)
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.Error(err)
		return err
	}

	log.Info("Master does not have fuzz coverage for latest commit, adding to queue")

	report = &db.CoverageReport{
		Commit:     commit,
		IsMaster:   true,
		IsFuzz:     true,
		BaseCommit: commit,
	}

	err = db.CreateCoverageReport(report)
	if err != nil {
		log.Errorf("Error creating fuzz coverage report: %s", err)
		return err
	}

	return startMasterFuzzCoverageExecution(report, commit)
}

func checkMasterCoverage(c *github.Client) error {
	log.Info("Checking master coverage...")
	master, _, err := c.Repositories.GetBranch(context.Background(), "bitcoin", "bitcoin", "master", 0)
	if err != nil {
		log.Error(err)
		return err
	}

	log.Debug("Latest commit: %s", master.GetCommit().GetSHA())

	commit := master.GetCommit().GetSHA()
	report, err := db.GetCoverageReportByCommitMaster(commit)
	if err == nil {
		if report.Status == db.COVERAGE_REPORT_STATUS_PENDING {
			log.Info("Master coverage is already pending for latest commit")
			return nil
		}
		if report.GeneratedAt != nil {
			log.Info("Master has coverage for latest commit")
			return nil
		}

		log.Info("Master coverage exists but the HTML report is missing, re-running coverage")
		return startMasterCoverageExecution(report, commit)
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.Error(err)
		return err
	}

	log.Info("Master does not have coverage for latest commit, adding to queue")

	report = &db.CoverageReport{
		Commit:     commit,
		IsMaster:   true,
		BaseCommit: commit,
	}

	err = db.CreateCoverageReport(report)
	if err != nil {
		log.Errorf("Error creating coverage report: %s", err)
		return err
	}

	err = startMasterCoverageExecution(report, commit)
	if err != nil {
		return err
	}

	err, runMutations := isTimeToRunMutationsAgain()
	if err != nil {
		log.Error(err)
		return err
	}

	if runMutations {
		log.Info("Time to run mutations again")

		params := StateMachineInput{
			Params: types.JobParams{
				Commit:     commit,
				IsMaster:   "true",
				PRNumber:   "0",
				BaseCommit: commit,
			},
		}
		paramsJSON, err := json.Marshal(params)
		if err != nil {
			log.Error(err)
			return err
		}

		_, err = stateMachine.StartExecution(&sfn.StartExecutionInput{
			StateMachineArn: aws.String(cfg.MutationMachineARN),
			Input:           aws.String(string(paramsJSON)),
		})
		if err != nil {
			log.Error(err)
			return err
		}
		err = createPendingMutationResult(commit)
		if err != nil {
			log.Error(err)
			return err
		}
	}

	return nil
}

func createPendingMutationResult(commit string) error {
	mutation := db.MutationResult{
		Commit: commit,
		State:  db.StatusStarted,
	}

	err := db.CreateMutationResult(&mutation)
	if err != nil {
		log.Error("Error creating mutation result", err)
		return err
	}

	log.Infof("Pending mutation result created for commit %s", commit)
	return nil
}

func isTimeToRunMutationsAgain() (error, bool) {
	result, err := db.GetLatestMutationResult()
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.Info("No mutation results found, running initial mutation job")
			return nil, true
		}
		log.Error(err)
		return err, false
	}

	log.Info("Time of latest mutation result: %s", result.CreatedAt.Format(time.RFC3339))

	if result.State == db.StatusStarted {
		// re run after 24 hours
		log.Info("It's been 36 hours since mutation run that didn't finish, try again")
		return nil, result.CreatedAt.Add(36 * time.Hour).Before(time.Now())
	}

	// last one was completed successfully so delay next run by 7 days
	log.Info("It's been 7 days since the last successful mutation run. Run another one.")
	return nil, result.CreatedAt.Add(7 * 24 * time.Hour).Before(time.Now())
}

func handlePullRequest(pr *github.PullRequest) error {
	log.Debugf("Processing PR %d", pr.GetNumber())
	err := db.UpdateOrCreatePR(pr)
	if err != nil {
		log.Error(err)
		return err
	}

	dbPR, err := db.GetPR(pr.GetNumber())
	if err != nil {
		log.Error(err)
		return err
	}

	if pr.GetState() == "open" {
		hasReport, err := db.HasCoverageReportForCommitPR(dbPR.Head, dbPR.Number)
		if err != nil {
			log.Error(err)
			return err
		}

		if hasReport {
			log.Infof("PR %d has coverage for latest commit", dbPR.Number)
			return nil
		}

		log.Info("PR does not have coverage for latest commit, triggering coverage job")

		masterReport, err := db.GetLatestMasterCoverageReport()
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				log.Infof("Skipping coverage job for PR %d until master coverage is available", dbPR.Number)
				return nil
			}
			log.Error(err)
			return err
		}
		report := &db.CoverageReport{
			Commit:     dbPR.Head,
			IsMaster:   false,
			PRNumber:   dbPR.Number,
			BaseCommit: masterReport.Commit,
		}

		err = db.CreateCoverageReport(report)
		if err != nil {
			log.Errorf("Error creating coverage report: %s", err)
			return err
		}

		params := StateMachineInput{
			Params: types.JobParams{
				Commit:     dbPR.Head,
				IsMaster:   "false",
				PRNumber:   fmt.Sprint(dbPR.Number),
				BaseCommit: masterReport.Commit,
			},
		}
		paramsJson, err := json.Marshal(params)
		if err != nil {
			log.Error(err)
			return err
		}

		execution, err := stateMachine.StartExecution(&sfn.StartExecutionInput{
			StateMachineArn: aws.String(cfg.StateMachineARN),
			Input:           aws.String(string(paramsJson)),
		})
		if err != nil {
			log.Error(err)
			return err
		}

		err = db.UpdateCoverageReportTrace(report.ID, aws.StringValue(execution.ExecutionArn), "")
		if err != nil {
			log.Errorf("Error updating coverage report trace: %s", err)
			return err
		}
	}

	return nil
}

func checkPullsCoverage(c *github.Client) error {
	log.Info("Syncing PRs from GitHub...")
	lastDBUpdate, err := db.GetLatestPRUpdate()
	if err != nil {
		log.Error(err)
		return err
	}

	log.Debugf("Last DB update: %s", lastDBUpdate.Format(time.RFC3339))

	page := 0
mainLoop:
	for {
		log.Debugf("Retrieving page %d", page)
		prs, _, err := c.PullRequests.List(context.Background(), "bitcoin", "bitcoin", &github.PullRequestListOptions{
			State:     "all",
			Sort:      "updated",
			Direction: "desc",
			ListOptions: github.ListOptions{
				PerPage: 20,
				Page:    page,
			},
		})

		if err != nil {
			log.Errorf("Error retrieving PRs: %s", err)
			return err
		}

		if len(prs) == 0 {
			break
		}

		for _, pr := range prs {
			if pr.GetUpdatedAt().Before(lastDBUpdate) {
				break mainLoop
			}

			if pr.GetUpdatedAt().Before(time.Now().Add(-2 * time.Hour)) {
				break mainLoop
			}

			if err := handlePullRequest(pr); err != nil {
				log.Errorf("Error handling PR: %s", err)
				return err
			}
		}

		page++
	}

	return nil
}

func syncGitHubActivity(c *github.Client) error {
	if err := checkMasterCoverage(c); err != nil {
		log.Errorf("Error checking master coverage: %s", err)
		return err
	}

	if err := checkMasterFuzzCoverage(c); err != nil {
		// The fuzz job is a side report: losing it must not stop PR and master coverage syncing.
		log.Errorf("Error checking master fuzz coverage: %s", err)
	}

	if err := checkPullsCoverage(c); err != nil {
		log.Errorf("Error checking PRs coverage: %s", err)
		return err
	}

	return nil
}

func HandleRequest(ctx context.Context, event interface{}) (string, error) {
	log.Info("GitHub Activity Sync starting")
	log.Debug("Loading config...")
	if err := config.Load(&cfg); err != nil {
		log.Fatalf("Error loading config: %s", err)
	}

	log.Debug("Connecting to database...")
	if err := db.Connect(cfg.DatabaseConfig); err != nil {
		log.Fatalf("Error connecting to database: %s", err)
	}

	ts := oauth2.StaticTokenSource(
		&oauth2.Token{AccessToken: cfg.Github.AccessToken},
	)
	client := github.NewClient(oauth2.NewClient(ctx, ts))

	sess := session.Must(session.NewSession())
	stateMachine = sfn.New(sess)

	log.Info("Now syncing GitHub activity...")
	if err := syncGitHubActivity(client); err != nil {
		log.Fatalf("Error checking GitHub activity: %s", err)
	}

	log.Info("GitHub Activity Sync finished")

	return "OK", nil
}

func main() {
	lambda.Start(HandleRequest)
}

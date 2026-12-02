package db

import (
	"errors"
	"time"

	"gorm.io/gorm"
)

const (
	COVERAGE_REPORT_STATUS_PENDING = "pending"
	COVERAGE_REPORT_STATUS_SUCCESS = "success"
	COVERAGE_REPORT_STATUS_FAILURE = "failure"
)

type CoverageReport struct {
	ID                       int                                      `json:"id,omitempty" gorm:"primaryKey"`
	Status                   string                                   `json:"status" gorm:"default:pending"`
	FailureReason            string                                   `json:"failure_reason"`
	BenchmarkStatus          string                                   `json:"benchmark_status" gorm:"default:pending"`
	IsMaster                 bool                                     `json:"is_master" gorm:"index:idx_coverage_reports_commit_is_master,priority:2"`
	IsFuzz                   bool                                     `json:"is_fuzz" gorm:"index:idx_coverage_reports_commit_is_fuzz"`
	PRNumber                 int                                      `json:"pr_number" gorm:"index:idx_coverage_reports_pr_number_created_at,priority:1"`
	Commit                   string                                   `json:"commit" gorm:"index:idx_coverage_reports_commit_is_master,priority:1"`
	BaseCommit               string                                   `json:"base_commit"`
	StepFunctionExecutionARN string                                   `json:"step_function_execution_arn"`
	CoverageBatchJobID       string                                   `json:"coverage_batch_job_id"`
	BaseReport               *CoverageReport                          `json:"base_report" gorm:"-"`
	Benchmarks               []BenchmarkResult                        `json:"-" gorm:"foreignKey:CoverageReportID;constraint:OnDelete:CASCADE"`
	BenchmarksGrouped        map[string]*BenchmarkResult              `json:"benchmarks_grouped" gorm:"-"`
	Hunks                    []CoverageFileHunk                       `json:"-" gorm:"foreignKey:CoverageReportID;constraint:OnDelete:CASCADE"`
	Coverage                 map[string]map[string][]CoverageFileHunk `json:"coverage" gorm:"-"`
	GeneratedAt              *time.Time                               `json:"generated_at"`
	CreatedAt                time.Time                                `json:"created_at" gorm:"index:idx_coverage_reports_pr_number_created_at,priority:2,sort:desc"`
}

type CoverageFileHunkLine struct {
	ID                 int    `json:"id,omitempty" gorm:"primaryKey"`
	CoverageFileHunkID int    `json:"hunk_id" gorm:"index"`
	LineNumber         int    `json:"line_number"`
	Content            string `json:"content"`
	Highlight          bool   `json:"highlight"`
	Context            bool   `json:"context"`
	Covered            bool   `json:"covered"`
	Tested             bool   `json:"tested"`
}

type CoverageFileHunk struct {
	ID               int `json:"id,omitempty" gorm:"primaryKey"`
	CoverageReportID int `json:"coverage_report_id" gorm:"index"`

	CoverageType string                 `json:"coverage_type"`
	Filename     string                 `json:"filename"`
	Lines        []CoverageFileHunkLine `json:"lines" gorm:"foreignKey:CoverageFileHunkID;constraint:OnDelete:CASCADE"`
}

func coverageReportWithDetails() *gorm.DB {
	return DB.Preload("Benchmarks").Preload("Hunks").Preload("Hunks.Lines")
}

func CreateCoverageReport(report *CoverageReport) error {
	return DB.Create(report).Error
}

func GetCoverageReport(id int) (*CoverageReport, error) {
	var report CoverageReport
	err := coverageReportWithDetails().Where("id = ?", id).First(&report).Error
	return &report, err
}

func GetCoverageReportByCommitPr(commit string, prNum int) (*CoverageReport, error) {
	var report CoverageReport
	err := DB.Preload("Hunks").Preload("Benchmarks").Where("commit = ? AND pr_number = ?", commit, prNum).First(&report).Error
	return &report, err
}

func GetOrCreateCoverageReportByCommitPr(commit string, prNum int, baseCommit string) (*CoverageReport, error) {
	report, err := GetCoverageReportByCommitPr(commit, prNum)
	if err != nil {
		if err.Error() == "record not found" {
			report = &CoverageReport{
				PRNumber:   prNum,
				Commit:     commit,
				IsMaster:   false,
				BaseCommit: baseCommit,
			}

			err = CreateCoverageReport(report)
			if err != nil {
				return nil, err
			}
		} else {
			return nil, err
		}
	}

	return report, nil
}

func GetCoverageReportByCommitMaster(commit string) (*CoverageReport, error) {
	var report CoverageReport
	err := DB.Preload("Hunks").Preload("Benchmarks").Where("commit = ? AND is_master = ? AND is_fuzz = ?", commit, true, false).First(&report).Error
	return &report, err
}

func GetOrCreateCoverageReportByCommitMaster(commit string) (*CoverageReport, error) {
	report, err := GetCoverageReportByCommitMaster(commit)
	if err != nil {
		if err.Error() == "record not found" {
			report = &CoverageReport{
				Commit:     commit,
				BaseCommit: commit,
				IsMaster:   true,
			}

			err = CreateCoverageReport(report)
			if err != nil {
				return nil, err
			}
		} else {
			return nil, err
		}
	}

	return report, nil
}

func GetCoverageReportByCommitMasterFuzz(commit string) (*CoverageReport, error) {
	var report CoverageReport
	err := DB.Preload("Hunks").Preload("Benchmarks").Where("commit = ? AND is_master = ? AND is_fuzz = ?", commit, true, true).First(&report).Error
	return &report, err
}

func GetOrCreateCoverageReportByCommitMasterFuzz(commit string) (*CoverageReport, error) {
	report, err := GetCoverageReportByCommitMasterFuzz(commit)
	if err != nil {
		if err.Error() == "record not found" {
			report = &CoverageReport{
				Commit:     commit,
				BaseCommit: commit,
				IsMaster:   true,
				IsFuzz:     true,
			}

			err = CreateCoverageReport(report)
			if err != nil {
				return nil, err
			}
		} else {
			return nil, err
		}
	}

	return report, nil
}

func UpdateCoverageReport(reportID int, status string, benchStatus string, baseCommit string) error {
	return DB.Model(&CoverageReport{}).Where("id = ?", reportID).Updates(map[string]interface{}{
		"status":           status,
		"failure_reason":   "",
		"benchmark_status": benchStatus,
		"base_commit":      baseCommit,
	}).Error
}

func UpdateCoverageReportFailure(reportID int, reason string) error {
	return DB.Model(&CoverageReport{}).Where("id = ?", reportID).Updates(map[string]interface{}{
		"status":         COVERAGE_REPORT_STATUS_FAILURE,
		"failure_reason": reason,
	}).Error
}

func UpdateCoverageReportTrace(reportID int, stepFunctionExecutionARN string, coverageBatchJobID string) error {
	updates := map[string]interface{}{}
	if stepFunctionExecutionARN != "" {
		updates["step_function_execution_arn"] = stepFunctionExecutionARN
	}
	if coverageBatchJobID != "" {
		updates["coverage_batch_job_id"] = coverageBatchJobID
	}
	if len(updates) == 0 {
		return nil
	}

	return DB.Model(&CoverageReport{}).Where("id = ?", reportID).Updates(updates).Error
}

func UpdateCoverageReportGeneratedAt(reportID int, generatedAt time.Time) error {
	return DB.Model(&CoverageReport{}).Where("id = ?", reportID).Update("generated_at", generatedAt).Error
}

func HasCoverageReportForCommitMaster(commit string) (bool, error) {
	var count int64
	err := DB.Model(&CoverageReport{}).Where("commit = ? AND is_master = ? AND is_fuzz = ?", commit, true, false).Count(&count).Error
	return count > 0, err
}

func HasCoverageReportForCommitMasterFuzz(commit string) (bool, error) {
	var count int64
	err := DB.Model(&CoverageReport{}).Where("commit = ? AND is_master = ? AND is_fuzz = ?", commit, true, true).Count(&count).Error
	return count > 0, err
}

func HasCoverageReportForCommitPR(commit string, prNum int) (bool, error) {
	var count int64
	err := DB.Model(&CoverageReport{}).Where("commit = ? AND pr_number = ? AND is_master = ?", commit, prNum, false).Count(&count).Error
	return count > 0, err
}

func CreateCoverageHunks(reportID int, hunks []*CoverageFileHunk) error {
	err := DB.Where("coverage_report_id = ?", reportID).Delete(&CoverageFileHunk{}).Error
	if err != nil {
		return err
	}

	err = DB.CreateInBatches(hunks, 100).Error
	if err != nil {
		return err
	}

	return nil
}

func GetLatestMasterCoverageReport() (*CoverageReport, error) {
	var report CoverageReport
	err := DB.Preload("Benchmarks").Where("is_master = ? AND is_fuzz = ? AND status = ? AND benchmark_status = ?", true, false, COVERAGE_REPORT_STATUS_SUCCESS, BENCHMARK_STATUS_SUCCESS).Order("created_at desc").First(&report).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = DB.Preload("Benchmarks").Where("is_master = ? AND is_fuzz = ? AND status = ?", true, false, COVERAGE_REPORT_STATUS_SUCCESS).Order("created_at desc").First(&report).Error
	}
	return &report, err
}

func GetLatestMasterFuzzCoverageReport() (*CoverageReport, error) {
	var report CoverageReport
	err := DB.Where("is_master = ? AND is_fuzz = ? AND status = ?", true, true, COVERAGE_REPORT_STATUS_SUCCESS).Order("created_at desc").First(&report).Error
	return &report, err
}

func GetNewestMasterFuzzCoverageReport() (*CoverageReport, error) {
	var report CoverageReport
	err := DB.Where("is_master = ? AND is_fuzz = ?", true, true).Order("created_at desc").First(&report).Error
	return &report, err
}

func GetLatestPullCoverageReport(prNum int) (*CoverageReport, error) {
	var report CoverageReport
	err := coverageReportWithDetails().Where("pr_number = ? AND status IN ?", prNum, []string{
		COVERAGE_REPORT_STATUS_SUCCESS,
		COVERAGE_REPORT_STATUS_PENDING,
		COVERAGE_REPORT_STATUS_FAILURE,
	}).Order("created_at desc").First(&report).Error
	return &report, err
}

func GetMasterCoverageReport(commit string) (*CoverageReport, error) {
	var report CoverageReport
	err := DB.Preload("Benchmarks").Where("commit = ? AND is_master = ? AND is_fuzz = ?", commit, true, false).First(&report).Error
	return &report, err
}

func GetPullReports(number int) ([]*CoverageReport, error) {
	var reports []*CoverageReport
	err := DB.Where("pr_number = ?", number).Order("created_at desc").Find(&reports).Error
	return reports, err
}

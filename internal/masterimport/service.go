package masterimport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"transport-app/internal/shared/ports"
)

// Service is the import application layer: template CRUD, staging,
// validation, and commit orchestration.
type Service struct {
	repo   *Repository
	writer MasterWriter
	idGen  ports.IDGenerator
}

// NewService wires the store, the master-writing seam and an id generator.
func NewService(repo *Repository, writer MasterWriter, idGen ports.IDGenerator) *Service {
	return &Service{repo: repo, writer: writer, idGen: idGen}
}

// TemplateInput is the create form payload.
type TemplateInput struct {
	Name       string
	EntityType EntityType
	FileFormat string
	ColumnMap  map[string]string
	Options    Options
}

// CreateTemplate validates and stores a mapping template.
func (s *Service) CreateTemplate(ctx context.Context, tenantID, userID string, in TemplateInput) (*Template, error) {
	tenantID = strings.TrimSpace(tenantID)
	if tenantID == "" {
		return nil, fmt.Errorf("%w: tenant is required", ErrInvalid)
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, fmt.Errorf("%w: template name is required", ErrInvalid)
	}
	if !in.EntityType.Valid() {
		return nil, fmt.Errorf("%w: unknown entity type %q", ErrInvalid, in.EntityType)
	}
	format := strings.ToLower(strings.TrimSpace(in.FileFormat))
	if format == "" {
		format = "csv"
	}
	if format != "csv" {
		return nil, fmt.Errorf("%w: only csv is supported (no xlsx parser is installed)", ErrUnsupported)
	}
	columnMap := map[string]string{}
	for h, f := range in.ColumnMap {
		h, f = strings.TrimSpace(h), strings.TrimSpace(f)
		if h == "" || f == "" {
			continue
		}
		columnMap[h] = f
	}
	if err := ValidateColumnMap(in.EntityType, columnMap); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	opts := in.Options.Normalized()
	if err := opts.Validate(in.EntityType); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	t := &Template{
		ID:         s.idGen.GenerateUUID(),
		TenantID:   tenantID,
		Name:       name,
		EntityType: in.EntityType,
		FileFormat: format,
		ColumnMap:  columnMap,
		Options:    opts,
		CreatedBy:  userID,
		CreatedAt:  nowUTC(),
	}
	if err := s.repo.CreateTemplate(ctx, t); err != nil {
		return nil, err
	}
	return t, nil
}

// ListTemplates returns active templates for the tenant.
func (s *Service) ListTemplates(ctx context.Context, tenantID, entityType string) ([]*Template, error) {
	return s.repo.ListTemplates(ctx, tenantID, entityType)
}

// GetTemplate is tenant-scoped.
func (s *Service) GetTemplate(ctx context.Context, tenantID, id string) (*Template, error) {
	return s.repo.GetTemplate(ctx, tenantID, id)
}

// UpdateTemplateMapping validates and stores a new mapping/options set.
func (s *Service) UpdateTemplateMapping(ctx context.Context, tenantID, id string, columnMap map[string]string, opts Options) (*Template, error) {
	t, err := s.repo.GetTemplate(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	clean := map[string]string{}
	for h, f := range columnMap {
		h, f = strings.TrimSpace(h), strings.TrimSpace(f)
		if h == "" || f == "" {
			continue
		}
		clean[h] = f
	}
	if err := ValidateColumnMap(t.EntityType, clean); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	opts = opts.Normalized()
	if err := opts.Validate(t.EntityType); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, err)
	}
	if err := s.repo.UpdateTemplateMapping(ctx, tenantID, id, clean, opts); err != nil {
		return nil, err
	}
	t.ColumnMap, t.Options = clean, opts
	return t, nil
}

// UploadInput is one file staged against a template.
type UploadInput struct {
	TenantID       string
	UserID         string
	TemplateID     string
	FileName       string
	Data           io.Reader
	IdempotencyKey string
}

// Upload parses a CSV file, stages every row, and validates it against the
// template mapping. Replaying the same idempotency key returns the first job.
func (s *Service) Upload(ctx context.Context, in UploadInput) (*Job, error) {
	if strings.TrimSpace(in.TenantID) == "" {
		return nil, fmt.Errorf("%w: tenant is required", ErrInvalid)
	}
	tpl, err := s.repo.GetTemplate(ctx, in.TenantID, in.TemplateID)
	if err != nil {
		return nil, err
	}
	if tpl.FileFormat != "csv" {
		return nil, fmt.Errorf("%w: %s", ErrUnsupported, tpl.FileFormat)
	}

	jobID := s.jobID(in.TenantID, in.IdempotencyKey)
	if in.IdempotencyKey != "" {
		if existing, err := s.repo.GetJob(ctx, in.TenantID, jobID); err == nil {
			return existing, nil
		} else if !errors.Is(err, ErrNotFound) {
			return nil, err
		}
	}

	headers, rawRows, err := ParseCSV(in.Data)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, err)
	}

	// First upload with an unmapped template: persist the deterministic
	// header suggestion so the user can correct it on the job page.
	if len(tpl.ColumnMap) == 0 {
		tpl.ColumnMap = SuggestMapping(headers, tpl.EntityType)
		if err := s.repo.UpdateTemplateMapping(ctx, tpl.TenantID, tpl.ID, tpl.ColumnMap, tpl.Options); err != nil {
			return nil, err
		}
	}

	now := nowUTC()
	job := &Job{
		ID:         jobID,
		TenantID:   in.TenantID,
		TemplateID: tpl.ID,
		EntityType: tpl.EntityType,
		SourceFile: strings.TrimSpace(in.FileName),
		Status:     StatusParsing,
		TotalRows:  len(rawRows),
		CreatedBy:  in.UserID,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	rows := make([]*Row, 0, len(rawRows))
	for i, raw := range rawRows {
		rows = append(rows, &Row{
			ID:        s.idGen.GenerateUUID(),
			TenantID:  in.TenantID,
			JobID:     job.ID,
			RowNumber: i + 1,
			Status:    RowPending,
			Raw:       raw,
			CreatedAt: now,
		})
	}
	// Validate in memory first so one transaction stages the job and its
	// final row states: a split write could leave the job stuck in parsing.
	valid, invalid := validateRows(tpl, rows)
	job.Status = StatusValidating
	job.ValidRows, job.ErrorRows = valid, invalid
	if err := s.repo.CreateJobWithRows(ctx, job, rows); err != nil {
		// A concurrent replay of the same idempotency key lost the insert
		// race; return the job it created instead of failing the caller.
		if in.IdempotencyKey != "" && isUniqueViolation(err) {
			if existing, gerr := s.repo.GetJob(ctx, in.TenantID, jobID); gerr == nil {
				return existing, nil
			}
		}
		return nil, err
	}
	return job, nil
}

// jobID derives a stable id when the caller supplies an idempotency key.
func (s *Service) jobID(tenantID, key string) string {
	if strings.TrimSpace(key) == "" {
		return "imp_" + s.idGen.GenerateUUID()
	}
	sum := sha256.Sum256([]byte(tenantID + "|" + strings.TrimSpace(key)))
	return "imp_" + hex.EncodeToString(sum[:])[:32]
}

func validateRows(tpl *Template, rows []*Row) (valid, invalid int) {
	for _, row := range rows {
		if row.Status == RowImported || row.Status == RowSkipped {
			continue
		}
		mapped := ApplyMapping(row.Raw, tpl.ColumnMap)
		normalized, errs := ValidateRow(tpl.EntityType, mapped, tpl.Options)
		row.Normalized = normalized
		row.Errors = errs
		if len(errs) == 0 {
			row.Status = RowValid
			valid++
		} else {
			row.Status = RowInvalid
			invalid++
		}
	}
	return valid, invalid
}

// JobDetail is everything the job page renders.
type JobDetail struct {
	Job       *Job
	Template  *Template
	Rows      []*Row
	ErrorRows []*Row
	Headers   []string
	Mapping   map[string]string
	Options   Options
}

// GetJobDetail loads a job, its template, and staged rows (tenant-scoped).
func (s *Service) GetJobDetail(ctx context.Context, tenantID, jobID string) (*JobDetail, error) {
	job, err := s.repo.GetJob(ctx, tenantID, jobID)
	if err != nil {
		return nil, err
	}
	detail := &JobDetail{Job: job, Mapping: map[string]string{}, Options: Options{}.Normalized()}
	if tpl, err := s.repo.GetTemplate(ctx, tenantID, job.TemplateID); err == nil {
		detail.Template = tpl
		detail.Mapping = tpl.ColumnMap
		detail.Options = tpl.Options
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	rows, err := s.repo.ListRows(ctx, tenantID, jobID, "", 0)
	if err != nil {
		return nil, err
	}
	detail.Rows = rows
	for _, row := range rows {
		if row.Status == RowInvalid {
			detail.ErrorRows = append(detail.ErrorRows, row)
		}
	}
	detail.Headers = Headers(rows)
	return detail, nil
}

// ListJobs returns recent jobs for the tenant.
func (s *Service) ListJobs(ctx context.Context, tenantID string, limit, offset int) ([]*Job, error) {
	return s.repo.ListJobs(ctx, tenantID, limit, offset)
}

// GetJob is tenant-scoped.
func (s *Service) GetJob(ctx context.Context, tenantID, jobID string) (*Job, error) {
	return s.repo.GetJob(ctx, tenantID, jobID)
}

// Revalidate re-applies a (possibly edited) mapping to every staged row.
func (s *Service) Revalidate(ctx context.Context, tenantID, jobID string, columnMap map[string]string, opts Options) (*Job, error) {
	job, err := s.repo.GetJob(ctx, tenantID, jobID)
	if err != nil {
		return nil, err
	}
	switch job.Status {
	case StatusCompleted, StatusImporting, StatusCancelled:
		return nil, fmt.Errorf("%w: job is %s", ErrState, job.Status)
	}
	tpl, err := s.repo.GetTemplate(ctx, tenantID, job.TemplateID)
	if err != nil {
		return nil, err
	}
	tpl, err = s.UpdateTemplateMapping(ctx, tenantID, tpl.ID, columnMap, opts)
	if err != nil {
		return nil, err
	}
	if err := s.repo.ResetRowsForRevalidation(ctx, tenantID, jobID); err != nil {
		return nil, err
	}
	rows, err := s.repo.ListRows(ctx, tenantID, jobID, "", 0)
	if err != nil {
		return nil, err
	}
	valid, invalid := validateRows(tpl, rows)
	job.Status = StatusValidating
	job.ValidRows, job.ErrorRows = valid, invalid
	job.ErrorMessage = ""
	if err := s.repo.UpdateRows(ctx, rows); err != nil {
		return nil, err
	}
	if err := s.repo.UpdateJob(ctx, job); err != nil {
		return nil, err
	}
	return job, nil
}

// Commit imports every valid row through the master domain services.
// It is idempotent: a completed job returns unchanged, and natural-key
// dedupe plus row statuses make a crash-resumed commit safe.
func (s *Service) Commit(ctx context.Context, tenantID, jobID string) (*Job, error) {
	job, err := s.repo.GetJob(ctx, tenantID, jobID)
	if err != nil {
		return nil, err
	}
	switch job.Status {
	case StatusCompleted:
		return job, nil
	case StatusCancelled:
		return nil, ErrCancelled
	case StatusImporting:
		// resume after a crash; rows already imported are skipped below
	case StatusValidating:
		if job.ValidRows == 0 {
			return nil, fmt.Errorf("%w: no valid rows to import", ErrInvalid)
		}
		started := nowUTC()
		ok, err := s.repo.TransitionJob(ctx, tenantID, jobID, StatusValidating, StatusImporting, &started, nil)
		if err != nil {
			return nil, err
		}
		if !ok {
			reloaded, err := s.repo.GetJob(ctx, tenantID, jobID)
			if err != nil {
				return nil, err
			}
			if reloaded.Status == StatusCompleted {
				return reloaded, nil
			}
			return nil, fmt.Errorf("%w: job is %s", ErrState, reloaded.Status)
		}
		job.Status, job.StartedAt = StatusImporting, &started
	default:
		return nil, fmt.Errorf("%w: job is %s", ErrState, job.Status)
	}

	tpl, err := s.repo.GetTemplate(ctx, tenantID, job.TemplateID)
	if err != nil {
		return nil, err
	}
	rows, err := s.repo.ListRows(ctx, tenantID, jobID, RowValid, 0)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 && job.Status == StatusImporting {
		// nothing left to do (e.g. resumed after the last row committed)
		return s.finishJob(ctx, job)
	}
	if s.writer == nil {
		return nil, fmt.Errorf("%w: no master writer configured", ErrInvalid)
	}

	for _, row := range rows {
		if err := s.commitRow(ctx, tpl, row); err != nil {
			return nil, err
		}
	}
	return s.finishJob(ctx, job)
}

func (s *Service) commitRow(ctx context.Context, tpl *Template, row *Row) error {
	key, err := NaturalKey(tpl.EntityType, tpl.Options, row.Normalized)
	if err != nil {
		row.Status = RowInvalid
		row.Errors = append(row.Errors, ValidationError{Field: "_dedupe", Message: err.Error()})
		return s.repo.UpdateRow(ctx, row)
	}
	existingID, found, err := s.repo.FindMasterID(ctx, row.TenantID, tpl.EntityType, key)
	if err != nil {
		return err
	}
	if found && tpl.Options.Normalized().UpdateMode != "update" {
		row.Status = RowSkipped
		row.EntityID = existingID
		return s.repo.UpdateRow(ctx, row)
	}
	var entityID string
	if found {
		err = s.writer.Update(ctx, tpl.EntityType, existingID, row.Normalized)
		entityID = existingID
	} else {
		entityID, err = s.writer.Create(ctx, tpl.EntityType, row.Normalized)
	}
	if err != nil {
		row.Status = RowInvalid
		row.Errors = append(row.Errors, ValidationError{Field: "_commit", Message: err.Error()})
		return s.repo.UpdateRow(ctx, row)
	}
	row.Status = RowImported
	row.EntityID = entityID
	return s.repo.UpdateRow(ctx, row)
}

func (s *Service) finishJob(ctx context.Context, job *Job) (*Job, error) {
	rows, err := s.repo.ListRows(ctx, job.TenantID, job.ID, "", 0)
	if err != nil {
		return nil, err
	}
	var imported, invalid, valid int
	for _, row := range rows {
		switch row.Status {
		case RowImported:
			imported++
		case RowInvalid:
			invalid++
		case RowValid:
			valid++
		}
	}
	now := nowUTC()
	job.Status = StatusCompleted
	job.ImportedRows = imported
	job.ErrorRows = invalid
	job.ValidRows = valid
	job.FinishedAt = &now
	if err := s.repo.UpdateJob(ctx, job); err != nil {
		return nil, err
	}
	return job, nil
}

// Cancel stops a job that has not started importing. The transition is a CAS
// on the status just read, so a concurrent commit cannot be clobbered.
func (s *Service) Cancel(ctx context.Context, tenantID, jobID string) (*Job, error) {
	job, err := s.repo.GetJob(ctx, tenantID, jobID)
	if err != nil {
		return nil, err
	}
	switch job.Status {
	case StatusCompleted:
		return job, nil
	case StatusCancelled:
		return job, nil
	case StatusImporting:
		return nil, fmt.Errorf("%w: cannot cancel while importing", ErrState)
	}
	now := nowUTC()
	ok, err := s.repo.TransitionJob(ctx, tenantID, jobID, job.Status, StatusCancelled, nil, &now)
	if err != nil {
		return nil, err
	}
	if !ok {
		// Someone moved the job between the read and the CAS: report the
		// state that actually won instead of overwriting it.
		latest, err := s.repo.GetJob(ctx, tenantID, jobID)
		if err != nil {
			return nil, err
		}
		switch latest.Status {
		case StatusCompleted, StatusCancelled:
			return latest, nil
		case StatusImporting:
			return nil, fmt.Errorf("%w: cannot cancel while importing", ErrState)
		}
		return nil, fmt.Errorf("%w: job is %s", ErrState, latest.Status)
	}
	job.Status = StatusCancelled
	job.FinishedAt = &now
	job.UpdatedAt = now
	return job, nil
}

package accounting

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// AccountType is one of the five balance-sheet/P&L classes.
type AccountType string

const (
	AccountAsset     AccountType = "asset"
	AccountLiability AccountType = "liability"
	AccountEquity    AccountType = "equity"
	AccountIncome    AccountType = "income"
	AccountExpense   AccountType = "expense"
)

// NormalBalance is the side on which an account increases.
type NormalBalance string

const (
	NormalDebit  NormalBalance = "debit"
	NormalCredit NormalBalance = "credit"
)

// Well-known chart codes used by the automatic poster and the closing entry.
const (
	CodeAccountsReceivable = "1100"
	CodeBank               = "1200"
	CodeAccountsPayable    = "2100"
	CodeGSTPayable         = "2200"
	CodeRetainedEarnings   = "3100"
	CodeServiceRevenue     = "4100"
	CodeDriverPayout       = "5100"
	CodeFuelMaintenance    = "5200"
	CodeKharcha            = "5300"
)

// AccountHead is one node of the chart of accounts.
type AccountHead struct {
	ID            string        `json:"id"`
	TenantID      string        `json:"tenant_id"`
	Code          string        `json:"code"`
	Name          string        `json:"name"`
	AccountType   AccountType   `json:"account_type"`
	NormalBalance NormalBalance `json:"normal_balance"`
	ParentID      *string       `json:"parent_id,omitempty"`
	IsPostable    bool          `json:"is_postable"`
	IsSystem      bool          `json:"is_system"`
	IsActive      bool          `json:"is_active"`
}

// AccountNode is an AccountHead plus its children (hierarchy view).
type AccountNode struct {
	Account  AccountHead   `json:"account"`
	Children []AccountNode `json:"children,omitempty"`
}

func validAccountType(t AccountType) bool {
	switch t {
	case AccountAsset, AccountLiability, AccountEquity, AccountIncome, AccountExpense:
		return true
	}
	return false
}

func defaultNormalBalance(t AccountType) NormalBalance {
	switch t {
	case AccountAsset, AccountExpense:
		return NormalDebit
	default:
		return NormalCredit
	}
}

const accountColumns = `id, tenant_id, code, name, account_type, normal_balance,
	parent_id, is_postable, is_system, is_active`

func scanAccount(row interface{ Scan(...any) error }) (AccountHead, error) {
	var (
		a                        AccountHead
		parent                   sql.NullString
		postable, system, active bool
	)
	err := row.Scan(&a.ID, &a.TenantID, &a.Code, &a.Name, &a.AccountType,
		&a.NormalBalance, &parent, &postable, &system, &active)
	if err != nil {
		return AccountHead{}, err
	}
	if parent.Valid {
		a.ParentID = &parent.String
	}
	a.IsPostable, a.IsSystem, a.IsActive = postable, system, active
	return a, nil
}

// CreateAccountInput is the admin payload for a new account head.
type CreateAccountInput struct {
	Code          string      `json:"code"`
	Name          string      `json:"name"`
	AccountType   AccountType `json:"account_type"`
	NormalBalance string      `json:"normal_balance"`
	ParentID      string      `json:"parent_id"`
	IsPostable    *bool       `json:"is_postable"`
}

// UpdateAccountInput is the admin payload for an existing account head.
// Nil fields are left unchanged.
type UpdateAccountInput struct {
	Name          *string `json:"name"`
	ParentID      *string `json:"parent_id"`
	NormalBalance *string `json:"normal_balance"`
	IsPostable    *bool   `json:"is_postable"`
	IsActive      *bool   `json:"is_active"`
}

// CreateAccount adds a node to the caller tenant's chart of accounts.
// Postable rules: a parent with children is never postable, so creating a
// child demotes a leaf parent to a grouping head.
func (s *Service) CreateAccount(ctx context.Context, in CreateAccountInput) (AccountHead, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return AccountHead{}, err
	}
	code := strings.TrimSpace(in.Code)
	name := strings.TrimSpace(in.Name)
	if code == "" || name == "" {
		return AccountHead{}, fmt.Errorf("%w: code and name are required", ErrInvalid)
	}
	if !validAccountType(in.AccountType) {
		return AccountHead{}, fmt.Errorf("%w: bad account_type %q", ErrInvalid, in.AccountType)
	}
	normal := NormalBalance(strings.TrimSpace(in.NormalBalance))
	if normal == "" {
		normal = defaultNormalBalance(in.AccountType)
	}
	if normal != NormalDebit && normal != NormalCredit {
		return AccountHead{}, fmt.Errorf("%w: bad normal_balance %q", ErrInvalid, normal)
	}
	postable := true
	if in.IsPostable != nil {
		postable = *in.IsPostable
	}
	parentID := strings.TrimSpace(in.ParentID)

	var a AccountHead
	err = s.withTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM account_heads WHERE tenant_id = $1 AND code = $2`,
			tenant, code).Scan(&exists); err != nil {
			return err
		}
		if exists > 0 {
			return fmt.Errorf("%w: account code %s", ErrConflict, code)
		}
		if parentID != "" {
			parent, err := getAccountTx(ctx, tx, tenant, parentID)
			if err != nil {
				return err
			}
			// A parent groups; it must not stay postable once it has a child.
			if parent.IsPostable {
				if _, err := tx.ExecContext(ctx,
					`UPDATE account_heads SET is_postable = 0, updated_at = CURRENT_TIMESTAMP
					 WHERE tenant_id = $1 AND id = $2`, tenant, parentID); err != nil {
					return err
				}
			}
		} else {
			// A childless root can still be postable; nothing to demote.
			parentID = ""
		}

		id := uuid.NewString()
		_, err := tx.ExecContext(ctx,
			`INSERT INTO account_heads
				(id, tenant_id, code, name, account_type, normal_balance, parent_id, is_postable)
			 VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			id, tenant, code, name, string(in.AccountType), string(normal), nullable(parentID), postable)
		if err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: account code %s", ErrConflict, code)
			}
			return err
		}
		a, err = getAccountTx(ctx, tx, tenant, id)
		return err
	})
	return a, err
}

// UpdateAccount edits an account head. Type-changing fields (normal balance,
// parent) are refused once the account has ledger lines: history must stay
// interpretable.
func (s *Service) UpdateAccount(ctx context.Context, id string, in UpdateAccountInput) (AccountHead, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return AccountHead{}, err
	}
	var out AccountHead
	err = s.withTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		cur, err := getAccountTx(ctx, tx, tenant, id)
		if err != nil {
			return err
		}
		used, err := accountHasLinesTx(ctx, tx, tenant, id)
		if err != nil {
			return err
		}

		name := cur.Name
		if in.Name != nil && strings.TrimSpace(*in.Name) != "" {
			name = strings.TrimSpace(*in.Name)
		}
		normal := cur.NormalBalance
		if in.NormalBalance != nil {
			normal = NormalBalance(strings.TrimSpace(*in.NormalBalance))
			if normal != NormalDebit && normal != NormalCredit {
				return fmt.Errorf("%w: bad normal_balance", ErrInvalid)
			}
			if used && normal != cur.NormalBalance {
				return fmt.Errorf("%w: normal balance is immutable once posted", ErrInUse)
			}
		}
		postable := cur.IsPostable
		if in.IsPostable != nil {
			postable = *in.IsPostable
		}
		active := cur.IsActive
		if in.IsActive != nil {
			active = *in.IsActive
		}
		parentID := ""
		if cur.ParentID != nil {
			parentID = *cur.ParentID
		}
		if in.ParentID != nil {
			parentID = strings.TrimSpace(*in.ParentID)
			if used && parentID != deref(cur.ParentID) {
				return fmt.Errorf("%w: parent is immutable once posted", ErrInUse)
			}
			if parentID == id {
				return fmt.Errorf("%w: account cannot be its own parent", ErrInvalid)
			}
			if parentID != "" {
				parent, err := getAccountTx(ctx, tx, tenant, parentID)
				if err != nil {
					return err
				}
				if err := checkNoCycleTx(ctx, tx, tenant, id, parentID); err != nil {
					return err
				}
				if parent.IsPostable {
					if _, err := tx.ExecContext(ctx,
						`UPDATE account_heads SET is_postable = 0, updated_at = CURRENT_TIMESTAMP
						 WHERE tenant_id = $1 AND id = $2`, tenant, parentID); err != nil {
						return err
					}
				}
			}
		}
		if postable {
			var children int
			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM account_heads WHERE tenant_id = $1 AND parent_id = $2`,
				tenant, id).Scan(&children); err != nil {
				return err
			}
			if children > 0 {
				return fmt.Errorf("%w: account has children", ErrNotPostable)
			}
		}
		if cur.IsSystem && (parentID != deref(cur.ParentID) || normal != cur.NormalBalance || !active) {
			return fmt.Errorf("%w: system account is protected", ErrInvalid)
		}

		_, err = tx.ExecContext(ctx,
			`UPDATE account_heads
			 SET name = $1, normal_balance = $2, parent_id = $3, is_postable = $4,
			     is_active = $5, updated_at = CURRENT_TIMESTAMP
			 WHERE tenant_id = $6 AND id = $7`,
			name, string(normal), nullable(parentID), postable, active, tenant, id)
		if err != nil {
			return err
		}
		out, err = getAccountTx(ctx, tx, tenant, id)
		return err
	})
	return out, err
}

// DeleteAccount removes an unused account head. Accounts with children,
// balances or ledger lines are refused (deactivate instead).
func (s *Service) DeleteAccount(ctx context.Context, id string) error {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return err
	}
	return s.withTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		cur, err := getAccountTx(ctx, tx, tenant, id)
		if err != nil {
			return err
		}
		if cur.IsSystem {
			return fmt.Errorf("%w: system account cannot be deleted", ErrInUse)
		}
		var children int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM account_heads WHERE tenant_id = $1 AND parent_id = $2`,
			tenant, id).Scan(&children); err != nil {
			return err
		}
		used, err := accountHasLinesTx(ctx, tx, tenant, id)
		if err != nil {
			return err
		}
		if children > 0 || used {
			return fmt.Errorf("%w: account has children or postings", ErrInUse)
		}
		_, err = tx.ExecContext(ctx,
			`DELETE FROM account_heads WHERE tenant_id = $1 AND id = $2`, tenant, id)
		return err
	})
}

// ListAccounts returns the tenant's chart ordered by code.
func (s *Service) ListAccounts(ctx context.Context) ([]AccountHead, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.ready(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+accountColumns+` FROM account_heads WHERE tenant_id = $1 ORDER BY code`, tenant)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AccountHead
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AccountTree returns the chart as a hierarchy, sorted by code.
func (s *Service) AccountTree(ctx context.Context) ([]AccountNode, error) {
	accounts, err := s.ListAccounts(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*AccountHead, len(accounts))
	children := make(map[string][]string, len(accounts))
	var roots []string
	for i := range accounts {
		a := &accounts[i]
		byID[a.ID] = a
		if a.ParentID != nil && *a.ParentID != "" {
			children[*a.ParentID] = append(children[*a.ParentID], a.ID)
			continue
		}
		roots = append(roots, a.ID)
	}
	// A child whose parent vanished (tenant guard, bad data) must not
	// disappear from the tree: treat it as a root.
	for _, a := range accounts {
		if a.ParentID != nil && *a.ParentID != "" {
			if _, ok := byID[*a.ParentID]; !ok {
				roots = append(roots, a.ID)
			}
		}
	}
	var build func(id string) AccountNode
	build = func(id string) AccountNode {
		out := AccountNode{Account: *byID[id]}
		for _, childID := range children[id] {
			out.Children = append(out.Children, build(childID))
		}
		return out
	}
	out := make([]AccountNode, 0, len(roots))
	for _, id := range roots {
		out = append(out, build(id))
	}
	return out, nil
}

// GetAccount returns one account head for the caller's tenant.
func (s *Service) GetAccount(ctx context.Context, id string) (AccountHead, error) {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return AccountHead{}, err
	}
	if err := s.ready(); err != nil {
		return AccountHead{}, err
	}
	row := s.db.QueryRowContext(ctx,
		`SELECT `+accountColumns+` FROM account_heads WHERE tenant_id = $1 AND id = $2`, tenant, id)
	a, err := scanAccount(row)
	if err == sql.ErrNoRows {
		return AccountHead{}, ErrNotFound
	}
	return a, err
}

func getAccountTx(ctx context.Context, tx *sql.Tx, tenant, id string) (AccountHead, error) {
	row := tx.QueryRowContext(ctx,
		`SELECT `+accountColumns+` FROM account_heads WHERE tenant_id = $1 AND id = $2`, tenant, id)
	a, err := scanAccount(row)
	if err == sql.ErrNoRows {
		return AccountHead{}, ErrNotFound
	}
	return a, err
}

func accountHasLinesTx(ctx context.Context, tx *sql.Tx, tenant, id string) (bool, error) {
	var n int
	err := tx.QueryRowContext(ctx,
		`SELECT (SELECT COUNT(*) FROM money_ledger WHERE tenant_id = $1 AND account_id = $2)
		      + (SELECT COUNT(*) FROM account_balances WHERE tenant_id = $1 AND account_id = $2)`,
		tenant, id).Scan(&n)
	return n > 0, err
}

// checkNoCycleTx walks up from candidate parent: the account being moved may
// not appear in its own ancestor chain.
func checkNoCycleTx(ctx context.Context, tx *sql.Tx, tenant, accountID, parentID string) error {
	seen := map[string]bool{}
	cur := parentID
	for cur != "" {
		if cur == accountID {
			return fmt.Errorf("%w: parent chain would cycle", ErrInvalid)
		}
		if seen[cur] {
			return fmt.Errorf("%w: parent chain would cycle", ErrInvalid)
		}
		seen[cur] = true
		var next sql.NullString
		err := tx.QueryRowContext(ctx,
			`SELECT parent_id FROM account_heads WHERE tenant_id = $1 AND id = $2`, tenant, cur).Scan(&next)
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if next.Valid {
			cur = next.String
		} else {
			cur = ""
		}
	}
	return nil
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// defaultChart is the starter chart seeded lazily for a tenant. Parents are
// grouping heads (non-postable); leaves are postable.
var defaultChart = []struct {
	Code, Name string
	Type       AccountType
	Normal     NormalBalance
	Parent     string
	System     bool
}{
	{"1000", "Current Assets", AccountAsset, NormalDebit, "", false},
	{CodeAccountsReceivable, "Accounts Receivable", AccountAsset, NormalDebit, "1000", false},
	{CodeBank, "Bank - Current", AccountAsset, NormalDebit, "1000", false},
	{"2000", "Current Liabilities", AccountLiability, NormalCredit, "", false},
	{CodeAccountsPayable, "Accounts Payable", AccountLiability, NormalCredit, "2000", false},
	{CodeGSTPayable, "GST Payable", AccountLiability, NormalCredit, "2000", false},
	{"3000", "Equity", AccountEquity, NormalCredit, "", false},
	{CodeRetainedEarnings, "Retained Earnings", AccountEquity, NormalCredit, "3000", true},
	{"4000", "Income", AccountIncome, NormalCredit, "", false},
	{CodeServiceRevenue, "Service Revenue", AccountIncome, NormalCredit, "4000", false},
	{"5000", "Expenses", AccountExpense, NormalDebit, "", false},
	{CodeDriverPayout, "Driver Payout", AccountExpense, NormalDebit, "5000", false},
	{CodeFuelMaintenance, "Fuel & Maintenance", AccountExpense, NormalDebit, "5000", false},
	{CodeKharcha, "Kharcha", AccountExpense, NormalDebit, "5000", false},
}

// EnsureDefaultChart seeds the starter chart for the caller's tenant.
// Idempotent: existing codes are left untouched.
func (s *Service) EnsureDefaultChart(ctx context.Context) error {
	tenant, err := tenantOf(ctx)
	if err != nil {
		return err
	}
	return s.withTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return ensureDefaultChartTx(ctx, tx, tenant)
	})
}

func ensureDefaultChartTx(ctx context.Context, tx *sql.Tx, tenant string) error {
	ids := map[string]string{}
	for _, row := range defaultChart {
		var parent any
		if row.Parent != "" {
			if pid, ok := ids[row.Parent]; ok {
				parent = pid
			} else {
				// Parent belongs to another seeded call; resolve from DB.
				var pid string
				err := tx.QueryRowContext(ctx,
					`SELECT id FROM account_heads WHERE tenant_id = $1 AND code = $2`,
					tenant, row.Parent).Scan(&pid)
				if err != nil && err != sql.ErrNoRows {
					return err
				}
				parent = nullable(pid)
			}
		}
		// Leaves are postable; the demote UPDATE below fixes grouping heads.
		postable := true
		id := uuid.NewString()
		_, err := tx.ExecContext(ctx,
			`INSERT INTO account_heads
				(id, tenant_id, code, name, account_type, normal_balance, parent_id, is_postable, is_system)
			 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)
			 ON CONFLICT (tenant_id, code) DO NOTHING`,
			id, tenant, row.Code, row.Name, string(row.Type), string(row.Normal), parent, postable, row.System)
		if err != nil {
			return err
		}
		var resolved string
		if err := tx.QueryRowContext(ctx,
			`SELECT id FROM account_heads WHERE tenant_id = $1 AND code = $2`,
			tenant, row.Code).Scan(&resolved); err != nil {
			return err
		}
		ids[row.Code] = resolved
	}
	// Grouping heads must never stay postable if a tenant already made them so.
	_, err := tx.ExecContext(ctx,
		`UPDATE account_heads SET is_postable = 0, updated_at = CURRENT_TIMESTAMP
		 WHERE tenant_id = $1 AND id IN (
			SELECT DISTINCT parent_id FROM account_heads WHERE tenant_id = $1 AND parent_id IS NOT NULL
		 )`, tenant)
	return err
}

// accountIDByCodeTx resolves a chart code inside a transaction.
func accountIDByCodeTx(ctx context.Context, tx *sql.Tx, tenant, code string) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx,
		`SELECT id FROM account_heads WHERE tenant_id = $1 AND code = $2 AND is_active = 1`,
		tenant, code).Scan(&id)
	if err == sql.ErrNoRows {
		return "", fmt.Errorf("%w: account code %s", ErrNotFound, code)
	}
	return id, err
}

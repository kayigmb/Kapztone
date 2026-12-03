package passport

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/kayigmb/chaintrack/backend/internal/chain"
	"github.com/kayigmb/chaintrack/backend/internal/facility"
	"github.com/kayigmb/chaintrack/backend/internal/listq"
	"github.com/kayigmb/chaintrack/backend/internal/secret"
)

var (
	ErrNotFound          = errors.New("not found")
	ErrFacilityNotFound  = errors.New("facility not found")
	ErrFacilitySuspended = errors.New("facility suspended")
	ErrFacilityPending   = errors.New("facility pending approval")
	ErrLicenceExpired    = errors.New("facility licence expired")
	ErrNotHolder         = errors.New("not holder")
	ErrNotActive         = errors.New("passport not active")
	ErrOpenHandover      = errors.New("open handover exists")
	ErrReceiverInvalid   = errors.New("receiver invalid")
	ErrHandoverClosed    = errors.New("handover closed")
	ErrHandoverStale     = errors.New("handover stale")
	ErrNotRecipient      = errors.New("handover sent to someone else")
)

type Passport struct {
	ID string `json:"id"`
	// Code is the readable lot code (ACME-2026-0412); it works wherever the id does.
	Code           string `json:"code"`
	OrganisationID string `json:"organisation_id"` // current holder
	// FacilityID and Period are set on a passport issued at an origin
	// facility; TransformID on one made by a transform. Never both.
	FacilityID  *string `json:"facility_id"`
	TransformID *string `json:"transform_id"`
	// TemplateID is set on passports from before products needed no
	// template; it stays only because their data hash covers it.
	TemplateID    string `json:"-"`
	Commodity     string `json:"commodity"`
	Unit          string `json:"unit"`
	Quantity      int64  `json:"quantity"`
	Remaining     int64  `json:"remaining"`
	Period        *int64 `json:"period"`
	Status        string `json:"status"`
	DataHash      string `json:"data_hash"`
	HandoverCount int64  `json:"handover_count"`
	// HolderName is the holding organisation's name; IssuedByName the person
	// who issued or made the lot.
	HolderName   string     `json:"holder_name"`
	IssuedByName *string    `json:"issued_by_name,omitempty"`
	TxHash       *string    `json:"tx_hash"`
	AnchoredAt   *time.Time `json:"anchored_at"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	// Events is the journey so far; filled when one passport is fetched.
	Events []Event `json:"events,omitempty"`
}

type Event struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	FromOrg   *string   `json:"from_org"`
	ToOrg     *string   `json:"to_org"`
	Quantity  int64     `json:"quantity"`
	DataHash  string    `json:"data_hash"`
	TxHash    *string   `json:"tx_hash"`
	CreatedAt time.Time `json:"created_at"`
	// By is the person who did it (issued, sent, transformed, flagged,
	// revoked); ReceivedBy the one who signed a handover's receipt.
	By         *string `json:"by,omitempty"`
	ReceivedBy *string `json:"received_by,omitempty"`
	// The organisations' names, so the journey reads without lookups.
	FromName *string `json:"from_name"`
	ToName   *string `json:"to_name"`
}

type Location struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
}

func location(lat, lon *float64) *Location {
	if lat == nil || lon == nil {
		return nil
	}
	return &Location{*lat, *lon}
}

// What each list endpoint lets callers search and sort by.
var (
	List = listq.Config{
		Alias:  "p",
		Search: []string{"commodity", "status"},
		Sort:   []string{"commodity", "quantity", "status", listq.ColCreatedAt},
	}
	HandoverList = listq.Config{
		Alias:  "h",
		Search: []string{"note", "status"},
		Sort:   []string{"status", "deadline", listq.ColCreatedAt},
	}
)

const (
	passportBase = `p.id::text, p.code, p.organisation_id::text, p.facility_id::text, p.transform_id::text, COALESCE(p.template_id::text, ''), p.commodity,
	           p.unit, p.quantity, p.remaining, p.period, p.status, p.data_hash, p.handover_count,
	           p.tx_hash, p.anchored_at, p.created_at, p.updated_at`
	// columns is for RETURNING, which cannot join: the names come from subqueries.
	columns = passportBase + `,
	           (SELECT o.name FROM organisations o WHERE o.id = p.organisation_id),
	           (SELECT u.name FROM users u WHERE u.id = p.issued_by)`
	// readColumns with passportsFrom: reads join the names once instead.
	readColumns   = passportBase + `, po.name, pu.name`
	passportsFrom = `FROM passports p LEFT JOIN organisations po ON po.id = p.organisation_id
	                 LEFT JOIN users pu ON pu.id = p.issued_by`

	// An awaiting handover past its deadline reads as expired ($%[1]d = awaiting, $%[2]d = expired).
	handoverBaseFmt = `h.id::text, h.passport_id::text, h.from_org::text, h.to_org::text, h.stage, h.quantity, h.note,
	           h.data_hash, h.deadline,
	           CASE WHEN h.status = $%[1]d AND h.deadline < now() THEN $%[2]d ELSE h.status END,
	           true, h.sig_to IS NOT NULL, h.reject_reason, h.reject_reasons, h.responded_at, h.tx_hash, h.anchored_at,
	           h.created_at, h.updated_at, h.split_from::text, h.lat, h.lon, h.received_quantity,
	           h.receiver_lat, h.receiver_lon, h.seal_number, h.checklist`
	// handoverColumnsFmt is for RETURNING, which cannot join: names come from subqueries.
	handoverColumnsFmt = handoverBaseFmt + `,
	           (SELECT o.name FROM organisations o WHERE o.id = h.from_org),
	           (SELECT o.name FROM organisations o WHERE o.id = h.to_org),
	           (SELECT u.name FROM users u WHERE u.id = h.created_by), h.to_user::text,
	           (SELECT u.name FROM users u WHERE u.id = h.to_user),
	           (SELECT u.name FROM users u WHERE u.id = h.responded_by)`
	// handoverReadFmt with handoversFrom: reads join the names once instead.
	handoverReadFmt = handoverBaseFmt + `, hfo.name, hto.name, hcu.name, h.to_user::text, htu.name, hru.name`
	handoversFrom   = `FROM handovers h
	           LEFT JOIN organisations hfo ON hfo.id = h.from_org
	           LEFT JOIN organisations hto ON hto.id = h.to_org
	           LEFT JOIN users hcu ON hcu.id = h.created_by
	           LEFT JOIN users htu ON htu.id = h.to_user
	           LEFT JOIN users hru ON hru.id = h.responded_by`

	// visibleFmt: who may see a passport. Its holder, anyone it passed through,
	// and the receiver of a handover still awaiting an answer (they must be
	// able to inspect what they are asked to accept). $%[1]d is the gate.
	visibleFmt = `($%[1]d = '' OR p.organisation_id = NULLIF($%[1]d, '')::uuid
	  OR EXISTS (SELECT 1 FROM trace_events e WHERE e.passport_id = p.id AND NOT e.is_deleted
	             AND (e.from_org = NULLIF($%[1]d, '')::uuid OR e.to_org = NULLIF($%[1]d, '')::uuid))
	  OR EXISTS (SELECT 1 FROM handovers h WHERE h.passport_id = p.id AND NOT h.is_deleted
	             AND h.to_org = NULLIF($%[1]d, '')::uuid
	             AND h.status = '` + HandoverAwaiting + `' AND h.deadline >= now()))`

	// partyFmt: who may see a handover: its sender and its receiver.
	partyFmt = `($%[1]d = '' OR h.from_org = NULLIF($%[1]d, '')::uuid OR h.to_org = NULLIF($%[1]d, '')::uuid)`
)

func scan(row pgx.CollectableRow) (Passport, error) {
	var p Passport
	err := row.Scan(&p.ID, &p.Code, &p.OrganisationID, &p.FacilityID, &p.TransformID, &p.TemplateID, &p.Commodity, &p.Unit,
		&p.Quantity, &p.Remaining, &p.Period, &p.Status, &p.DataHash, &p.HandoverCount,
		&p.TxHash, &p.AnchoredAt, &p.CreatedAt, &p.UpdatedAt, &p.HolderName, &p.IssuedByName)
	return p, err
}

// eventColumns with eventsFrom: a journey event and the people in it, found
// through what it refers to (ref_id): the passport issued, the handover, the
// transform, the flag. Each name is one join, not a subquery per row.
const (
	eventColumns = `e.id::text, e.kind, e.from_org::text, e.to_org::text, e.quantity, e.data_hash, e.tx_hash, e.created_at,
	by_u.name, resp_u.name, from_o.name, to_o.name`
	eventsFrom = `FROM trace_events e
	LEFT JOIN handovers eh ON e.kind = '` + EventHandover + `' AND eh.id = e.ref_id
	LEFT JOIN LATERAL (SELECT CASE e.kind
	   WHEN '` + EventIssue + `' THEN (SELECT issued_by FROM passports WHERE id = e.ref_id)
	   WHEN '` + EventHandover + `' THEN eh.created_by
	   WHEN '` + EventTransform + `' THEN (SELECT created_by FROM transforms WHERE id = e.ref_id)
	   WHEN '` + EventFlag + `' THEN (SELECT raised_by FROM flags WHERE id = e.ref_id)
	   WHEN '` + EventRevoke + `' THEN (SELECT resolved_by FROM flags WHERE id = e.ref_id)
	 END AS by_id) x ON true
	LEFT JOIN users by_u ON by_u.id = x.by_id
	LEFT JOIN users resp_u ON resp_u.id = eh.responded_by
	LEFT JOIN organisations from_o ON from_o.id = e.from_org
	LEFT JOIN organisations to_o ON to_o.id = e.to_org`
)

func scanEvent(row pgx.CollectableRow) (Event, error) {
	var e Event
	err := row.Scan(&e.ID, &e.Kind, &e.FromOrg, &e.ToOrg, &e.Quantity, &e.DataHash, &e.TxHash, &e.CreatedAt,
		&e.By, &e.ReceivedBy, &e.FromName, &e.ToName)
	return e, err
}

func one[T any](rows pgx.Rows, err error, scan pgx.RowToFunc[T]) (T, error) {
	var zero T
	if err != nil {
		return zero, err
	}
	v, err := pgx.CollectExactlyOneRow(rows, scan)
	if errors.Is(err, pgx.ErrNoRows) {
		return zero, ErrNotFound
	}
	return v, err
}

func onePassport(rows pgx.Rows, err error) (Passport, error) { return one(rows, err, scan) }

// newID makes a time-ordered UUIDv7 in Go, the same kind the tables default
// to (uuidv7(), Postgres 18): no round trip to the database for an id.
func newID() string { return uuid.Must(uuid.NewV7()).String() }

type Store struct {
	Pool *pgxpool.Pool
	// Secrets opens organisations' signing keys.
	Secrets *secret.Box
	// Domain binds handover signatures to the deployed CustodyManager.
	Domain chain.Domain
}

// issueRecord is what a passport's data hash covers.
type issueRecord struct {
	ID             string `json:"id"`
	OrganisationID string `json:"organisation_id"`
	FacilityID     string `json:"facility_id"`
	TemplateID     string `json:"template_id,omitempty"` // older passports only
	Commodity      string `json:"commodity"`
	Unit           string `json:"unit"`
	Quantity       int64  `json:"quantity"`
	Period         int64  `json:"period"`
}

// Issue creates an origin passport after checking every rule the contract
// will check again: the facility is the organisation's, active and licensed.
// What was produced (commodity, unit, quantity) is the producer's declaration.
func (s Store) Issue(ctx context.Context, orgID, userID string, in IssueInput, now time.Time) (Passport, error) {
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return Passport{}, err
	}
	defer tx.Rollback(ctx)

	if err := lockOrigin(ctx, tx, orgID, in.FacilityID, now); err != nil {
		return Passport{}, err
	}
	if err := queueSplitYield(ctx, tx, in.Commodity); err != nil {
		return Passport{}, err
	}
	rec := issueRecord{OrganisationID: orgID, FacilityID: in.FacilityID,
		Commodity: in.Commodity, Unit: in.Unit, Quantity: in.Quantity, Period: int64(now.UTC().Year())}
	p, err := insertIssued(ctx, tx, rec, userID, now)
	if err != nil {
		return Passport{}, err
	}
	return p, tx.Commit(ctx)
}

// lockOrigin checks the facility is the organisation's, active and licensed
// (a licence is valid through its last day).
func lockOrigin(ctx context.Context, tx pgx.Tx, orgID, facilityID string, now time.Time) error {
	var status string
	var licenceValidTo *time.Time
	err := tx.QueryRow(ctx,
		`SELECT status, licence_valid_to FROM facilities
		 WHERE id = $1::uuid AND organisation_id = $2::uuid AND NOT is_deleted FOR SHARE`,
		facilityID, orgID).Scan(&status, &licenceValidTo)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrFacilityNotFound
	case err != nil:
		return err
	case status == facility.StatusPending:
		return ErrFacilityPending
	case status != facility.StatusActive:
		return ErrFacilitySuspended
	case licenceValidTo != nil && now.UTC().Format(facility.DateLayout) > licenceValidTo.Format(facility.DateLayout):
		return ErrLicenceExpired
	}
	return nil
}

// insertIssued writes the passport, its ISSUE trace event and its chain item.
func insertIssued(ctx context.Context, tx pgx.Tx, rec issueRecord, userID string, now time.Time) (Passport, error) {
	var err error
	rec.ID = newID()
	hash, err := chain.DataHash(rec)
	if err != nil {
		return Passport{}, err
	}
	dataHash := chain.Hex(hash)
	code, err := nextCode(ctx, tx, rec.OrganisationID, now)
	if err != nil {
		return Passport{}, err
	}
	p, err := onePassport(tx.Query(ctx,
		`INSERT INTO passports AS p (id, organisation_id, facility_id, commodity, unit,
		                             quantity, remaining, period, status, data_hash, issued_by, code)
		 VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $6, $7, $8, $9, $10::uuid, $11)
		 RETURNING `+columns,
		rec.ID, rec.OrganisationID, rec.FacilityID, rec.Commodity, rec.Unit, rec.Quantity, rec.Period,
		StatusActive, dataHash, userID, code))
	if err != nil {
		return Passport{}, err
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO trace_events (passport_id, ref_id, kind, to_org, quantity, data_hash)
		 VALUES ($1::uuid, $1::uuid, $2, $3::uuid, $4, $5)`, rec.ID, EventIssue, rec.OrganisationID, rec.Quantity, dataHash); err != nil {
		return Passport{}, err
	}
	return p, chain.Enqueue(ctx, tx, chain.KindPassportIssue, rec.ID, chain.PassportIssue{
		PassportID: rec.ID, Commodity: rec.Commodity, FacilityID: rec.FacilityID,
		Period: rec.Period, Quantity: rec.Quantity, DataHash: dataHash,
	})
}

func visible(n int) string { return fmt.Sprintf(visibleFmt, n) }

// Find lists the passports the gate may see. involved widens it to every lot
// the organisation was party to a handover of, even one rejected or cancelled.
func (s Store) Find(ctx context.Context, q listq.Query, gate, status string, involved bool) (listq.Page[Passport], error) {
	where := visible(1)
	if involved {
		where = `(` + where + ` OR EXISTS (SELECT 1 FROM handovers h WHERE h.passport_id = p.id AND NOT h.is_deleted
		           AND (h.from_org = NULLIF($1, '')::uuid OR h.to_org = NULLIF($1, '')::uuid)))`
	}
	return listq.Fetch(ctx, s.Pool, q, List, "SELECT "+readColumns, passportsFrom,
		[]string{where, `($2 = '' OR p.status = $2)`}, []any{gate, status}, scan)
}

// Get returns one passport with its journey.
func (s Store) Get(ctx context.Context, id, gate string) (Passport, error) {
	p, err := onePassport(s.Pool.Query(ctx,
		`SELECT `+readColumns+` `+passportsFrom+` WHERE p.id = $1::uuid AND NOT p.is_deleted AND `+visible(2), id, gate))
	if err != nil {
		return Passport{}, err
	}
	rows, err := s.Pool.Query(ctx,
		`SELECT `+eventColumns+` `+eventsFrom+`
		 WHERE e.passport_id = $1::uuid AND NOT e.is_deleted ORDER BY e.created_at, e.id`, id)
	if err != nil {
		return Passport{}, err
	}
	p.Events, err = pgx.CollectRows(rows, scanEvent)
	return p, err
}

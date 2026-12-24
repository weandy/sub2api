package candy

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strconv"
	"time"
)

// FeedScope comes from the dedicated billing job, never from a request body.
type FeedScope struct {
	Issuer      string
	Subject     string
	Account     int64
	A6TokenName string
}

type feedMessage struct {
	Event   string          `json:"event"`
	Grant   *grantMessage   `json:"grant"`
	Revoke  *revocation     `json:"revoke"`
	Receipt *receiptMessage `json:"receipt"`
	Supply  *supplyMessage  `json:"supply,omitempty"`
}

type revocation struct {
	Binding  string `json:"binding"`
	Revision int64  `json:"revision"`
}

type grantMessage struct {
	revocation
	Route    string     `json:"route_hash"`
	Price    string     `json:"price_version"`
	Cap      int64      `json:"cap_micros"`
	Until    time.Time  `json:"valid_until"`
	Feed     time.Time  `json:"feed_until"`
	Verified *time.Time `json:"verified_account_at"`
}

type receiptMessage struct {
	Request     string  `json:"request_id"`
	Correlation string  `json:"correlation"`
	Bill        string  `json:"bill_ref"`
	Currency    string  `json:"currency"`
	Micros      *int64  `json:"micros"`
	A6          *a6Cost `json:"a6"`
	Resolve     int64   `json:"resolve_receipt"`
	NoCharge    bool    `json:"no_charge"`
}

// A6 /api/log/self consumption row. Only project the fields needed for
// accounting. The caller must filter by the dedicated token before import.
type a6Cost struct {
	Token string `json:"token_name"`
	Quota *int64 `json:"quota"`
	Other string `json:"other"`
}

const maxReceiptMicros = 1_000_000_000_000

var routeDigest = regexp.MustCompile("^[a-f0-9]{64}$")
var exchangeRate = regexp.MustCompile(`^[0-9]{1,6}(\.[0-9]{1,12})?$`)

// ImportA6Row lets the existing billing job split an exact probe match
// before it attempts any fuzzy matching against customer traffic.
func ImportA6Row(ctx context.Context, db *sql.DB, scope FeedScope, raw []byte) error {
	var row struct {
		ID      int64  `json:"id"`
		Request string `json:"request_id"`
		Type    int    `json:"type"`
		a6Cost
	}
	if scope.Issuer != "a6" || len(raw) > 64<<10 || json.Unmarshal(raw, &row) != nil || row.Type != 2 ||
		row.Token == "" || row.Token != scope.A6TokenName || !identifier.MatchString(row.Request) || row.ID < 0 {
		return ErrInvalid
	}
	// Some user-facing exports redact the internal row ID. A6's reconciliation
	// code uses the unique request ID for these consumption records.
	ref := "a6-request-" + hash(row.Request)
	if row.ID > 0 {
		ref = "a6-log-" + strconv.FormatInt(row.ID, 10)
	}
	receipt := &receiptMessage{Request: row.Request, Bill: ref, Currency: "CNY", A6: &row.a6Cost}
	encoded, err := json.Marshal(receipt)
	if err != nil {
		return ErrInvalid
	}
	event, err := json.Marshal(feedMessage{Event: "a6-" + hash(string(encoded)), Receipt: receipt})
	if err != nil {
		return ErrInvalid
	}
	return ImportProbeFeed(ctx, db, scope, event)
}

func (t *probeTx) cost(scope FeedScope, r receiptMessage) (int64, error) {
	if r.Currency != "CNY" {
		return 0, ErrInvalid
	}
	if r.NoCharge {
		if r.A6 != nil || r.Micros == nil || *r.Micros != 0 || r.Correlation == "" || r.Request != "" {
			return 0, ErrInvalid
		}
		return 0, nil
	}
	if r.A6 == nil {
		if r.Micros == nil || *r.Micros < 0 || *r.Micros > maxReceiptMicros || scope.Issuer == "a6" {
			return 0, ErrInvalid
		}
		return *r.Micros, nil
	}
	a := r.A6
	if scope.Issuer != "a6" || r.Micros != nil || scope.A6TokenName == "" || a.Token != scope.A6TokenName || a.Quota == nil || *a.Quota < 0 {
		return 0, ErrInvalid
	}
	var other struct {
		Snapshot struct {
			Rate json.Number `json:"exchange_rate"`
		} `json:"channel_ratio_snapshot"`
	}
	if json.Unmarshal([]byte(a.Other), &other) != nil || !exchangeRate.MatchString(other.Snapshot.Rate.String()) {
		return 0, ErrInvalid
	}
	// One quota unit is two micro-units before conversion. Keep the
	// supplier's decimal snapshot exact until rounding up to a micro-yuan.
	var amount int64
	err := t.row(`SELECT v::bigint FROM (SELECT ceil($1::numeric*2*$2::numeric) v) cost
 WHERE $2::numeric>0 AND v BETWEEN 0 AND $3`, *a.Quota, other.Snapshot.Rate.String(), maxReceiptMicros).Scan(&amount)
	return amount, err
}

// ImportProbeFeed accepts exactly one event from a privileged local writer.
// The singleton lock also fences concurrent dispatch, revocation and recovery.
func ImportProbeFeed(ctx context.Context, db *sql.DB, scope FeedScope, raw []byte) error {
	var m feedMessage
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if scope.Account <= 0 || !identifier.MatchString(scope.Subject) || (scope.Issuer != "a6" && scope.Issuer != "df" && scope.Issuer != "oauth" && scope.Issuer != "account") ||
		len(raw) > 64<<10 || decoder.Decode(&m) != nil || decoder.Decode(new(any)) != io.EOF || !identifier.MatchString(m.Event) {
		return ErrInvalid
	}
	var kind, binding string
	switch {
	case m.Supply != nil && m.Grant == nil && m.Revoke == nil && m.Receipt == nil:
		kind = "supply"
	case m.Supply != nil:
		return ErrInvalid
	case m.Grant != nil && m.Revoke == nil && m.Receipt == nil:
		kind, binding = "grant", m.Grant.Binding
	case m.Revoke != nil && m.Grant == nil && m.Receipt == nil:
		kind, binding = "revoke", m.Revoke.Binding
	case m.Receipt != nil && m.Grant == nil && m.Revoke == nil:
		kind = "receipt"
	default:
		return ErrInvalid
	}
	if scope.Issuer == "account" && kind != "supply" {
		return ErrInvalid
	}
	canonical, err := json.Marshal(m)
	if err != nil {
		return ErrInvalid
	}
	digest := hash(string(canonical))
	return NewProbes(db, nil).write(ctx, func(t *probeTx) error {
		var old string
		err := t.row(`SELECT digest FROM candy_probe_feed_log WHERE issuer=$1 AND subject_ref=$2 AND account_id=$3 AND event_ref=$4`, scope.Issuer, scope.Subject, scope.Account, m.Event).Scan(&old)
		if err == nil {
			if old != digest {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var receipt int64
		switch kind {
		case "supply":
			err = t.importSupply(scope, *m.Supply)
		case "grant":
			err = t.applyGrant(scope, *m.Grant)
		case "revoke":
			err = t.revokeGrant(scope, *m.Revoke)
		case "receipt":
			receipt, err = t.importReceipt(scope, *m.Receipt)
		}
		if err != nil {
			return err
		}
		return t.exec(`INSERT INTO candy_probe_feed_log(issuer,subject_ref,account_id,event_ref,kind,digest,binding,receipt_id)
   VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,''),NULLIF($8::bigint,0))`, scope.Issuer, scope.Subject, scope.Account, m.Event, kind, digest, binding, receipt)
	})
}

func (t *probeTx) applyGrant(s FeedScope, g grantMessage) error {
	if !identifier.MatchString(g.Binding) || g.Revision < 1 || !routeDigest.MatchString(g.Route) || !identifier.MatchString(g.Price) ||
		g.Cap < 1 || g.Cap > 10000000 || !g.Feed.After(t.now) || g.Feed.After(g.Until) ||
		(s.Issuer != "oauth" && (g.Verified == nil || g.Verified.IsZero() || g.Verified.After(t.now))) || (s.Issuer == "oauth" && g.Verified != nil) {
		return ErrInvalid
	}
	var accepted bool
	return t.row(`INSERT INTO candy_probe_grants AS g(binding,account_id,route_hash,issuer,subject_ref,price_version,cap_micros,valid_until,feed_until,verified_account_at,source_revision)
 SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11
 WHERE NOT EXISTS(SELECT 1 FROM candy_probe_feed_log WHERE binding=$1 AND issuer=$4 AND subject_ref=$5 AND account_id=$2 AND kind='revoke')
 ON CONFLICT(binding) DO UPDATE SET valid_until=excluded.valid_until,feed_until=excluded.feed_until,
 verified_account_at=excluded.verified_account_at,source_revision=excluded.source_revision
 WHERE NOT g.revoked AND g.account_id=$2 AND g.route_hash=$3 AND g.issuer=$4 AND g.subject_ref=$5
 AND g.price_version=$6 AND g.cap_micros=$7 AND g.source_revision<$11 RETURNING true`,
		g.Binding, s.Account, g.Route, s.Issuer, s.Subject, g.Price, g.Cap, g.Until, g.Feed, g.Verified, g.Revision).Scan(&accepted)
}

func (t *probeTx) revokeGrant(s FeedScope, r revocation) error {
	if !identifier.MatchString(r.Binding) || r.Revision <= 0 {
		return ErrInvalid
	}
	var accepted bool
	err := t.row(`UPDATE candy_probe_grants SET revoked=true,source_revision=$5 WHERE binding=$1 AND account_id=$2 AND issuer=$3 AND subject_ref=$4 AND source_revision<$5 RETURNING true`,
		r.Binding, s.Account, s.Issuer, s.Subject, r.Revision).Scan(&accepted)
	if errors.Is(err, sql.ErrNoRows) {
		// Persist an early revocation in the feed log, even if the initial
		// grant has been delayed. Never act on another issuer's binding.
		return t.row("SELECT true WHERE NOT EXISTS(SELECT 1 FROM candy_probe_grants WHERE binding=$1)", r.Binding).Scan(&accepted)
	}
	if err != nil {
		return err
	}
	rows, err := t.QueryContext(t.ctx, `SELECT id FROM candy_probe_plans WHERE account_id=$1 AND settings->>'binding'=$2 AND NOT archived`, s.Account, r.Binding)
	if err != nil {
		return err
	}
	defer rows.Close()
	var plans []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			return err
		}
		plans = append(plans, id)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, id := range plans {
		if err = t.revoke(id, "grant_expired"); err != nil {
			return err
		}
	}
	return t.exec(`UPDATE candy_probe_plans SET enabled=false,next_at=NULL,state='{}',evidence='',revision=revision+1,blocked='grant_expired'
 WHERE account_id=$1 AND settings->>'binding'=$2 AND NOT archived`, s.Account, r.Binding)
}

func (t *probeTx) importReceipt(s FeedScope, r receiptMessage) (int64, error) {
	if (!r.NoCharge && !identifier.MatchString(r.Request)) || !identifier.MatchString(r.Bill) || r.Resolve < 0 || r.Correlation != "" && !identifier.MatchString(r.Correlation) {
		return 0, ErrInvalid
	}
	amount, err := t.cost(s, r)
	if err != nil {
		return 0, err
	}
	upstream := hash(s.Issuer + "\x00" + s.Subject + "\x00" + r.Request)
	if r.NoCharge {
		upstream = hash("no_charge\x00" + r.Correlation)
	}
	var receipt int64
	// A6 may omit our correlation. In that case require one and only one
	// matching upstream ID, and derive the day and purpose from the permit.
	err = t.row(`WITH matched AS (
 SELECT correlation,purpose,day,count(*) OVER() AS candidates FROM candy_probe_attempts
 WHERE currency='CNY' AND issuer=$1 AND subject_ref=$2 AND account_id=$3 AND intent_at IS NOT NULL AND sent_at IS NOT NULL
 AND (NOT $8 OR completed_at IS NOT NULL)
 AND (($4<>'' AND correlation=$4) OR ($4='' AND upstream_hash=$5)))
 INSERT INTO candy_probe_receipts(issuer,subject_ref,correlation,upstream_hash,bill_ref,purpose,currency,micros,sent_day,no_charge)
 SELECT $1,$2,correlation,$5,$6,purpose,'CNY',$7,day,$8 FROM matched WHERE candidates=1 RETURNING id`,
		s.Issuer, s.Subject, s.Account, r.Correlation, upstream, r.Bill, amount, r.NoCharge).Scan(&receipt)
	if err != nil {
		return 0, err
	}
	if r.Resolve != 0 {
		return receipt, t.resolveReceipt(r.Resolve, receipt)
	}
	return receipt, nil
}

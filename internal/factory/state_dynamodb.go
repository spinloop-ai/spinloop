// The shared state: the backlog, the records, the abort asks and the
// lease, standing in one namespace of one DynamoDB table, with the kept
// logs mirrored to S3 where the section names a bucket. The lease is what
// keeps the single-writer contract true across machines: one factory holds
// it, heartbeats it every pass, and a second factory is refused naming the
// holder. The state is machine-portable by intent — the namespace names
// the work, not the path — so a process that dies anywhere leaves the work
// where another process, on any machine that can reach the table, can pick
// it up with the same eyes.
package factory

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/smithy-go"
)

// Row kinds key the namespace's rows by sort-key prefix.
const (
	dynamoRowItem  = "item#"
	dynamoRowState = "state#"
	dynamoRowAbort = "abort#"
	dynamoRowLease = "lease"
)

// dynamoTable is the seam the shared state works the table through.
// The lease's conditional writes carry its own verbs rather than
// expression strings, so the semantics a fake answers for are the lease's,
// not a parser's; the AWS implementation builds the expressions.
type dynamoTable interface {
	// get reads one row; ok false where it stands nowhere.
	get(ctx context.Context, ns, kind string) (map[string]types.AttributeValue, bool, error)
	put(ctx context.Context, ns, kind string, attrs map[string]types.AttributeValue) error
	del(ctx context.Context, ns, kind string) error
	// queryPrefix reads every row whose kind key starts with prefix.
	queryPrefix(ctx context.Context, ns, prefix string) ([]map[string]types.AttributeValue, error)
	// acquireLease takes the namespace's lease: ok where it is now held,
	// false with the current holder named where it is not. A lease whose
	// heartbeat has lapsed is acquirable; the holder's own lease is
	// re-taken, so a crash-restart on the same machine is not locked out
	// by its own ghost.
	acquireLease(ctx context.Context, ns, holder string, expiresAt int64) (bool, string, error)
	// renewLease heartbeats the lease: ok false with the current holder
	// named where the lease is no longer ours.
	renewLease(ctx context.Context, ns, holder string, expiresAt int64) (bool, string, error)
	// releaseLease gives up the lease, best-effort: only our own.
	releaseLease(ctx context.Context, ns, holder string)
}

// newDynamoTable resolves the client the shared state signs with and
// names the table it works. A test seam.
var newDynamoTable = func(ctx context.Context, table string) (dynamoTable, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("resolving the AWS configuration for the state table %s: %v", table, err)
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	return &awsTable{table: table, client: dynamodb.NewFromConfig(cfg)}, nil
}

// errUnreachable wraps the table reads that say the table is not there to
// be worked, naming the shape it needs.
func errUnreachable(table string, err error) error {
	var ae smithy.APIError
	if errors.As(err, &ae) && (ae.ErrorCode() == "ResourceNotFoundException" || ae.ErrorCode() == "AccessDeniedException" || ae.ErrorCode() == "UnrecognizedClientException") {
		return fmt.Errorf("the state table %s does not answer: %v — stand the table up first (partition key ns, sort key k, both strings) and grant the run's identity read-write access; spinloop never creates it", table, err)
	}
	return fmt.Errorf("working the state table %s: %v", table, err)
}

// awsTable is the real seam: one DynamoDB table, expressions built here.
type awsTable struct {
	table  string
	client *dynamodb.Client
}

func (t *awsTable) key(ns, kind string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{
		"ns": &types.AttributeValueMemberS{Value: ns},
		"k":  &types.AttributeValueMemberS{Value: kind},
	}
}

func (t *awsTable) get(ctx context.Context, ns, kind string) (map[string]types.AttributeValue, bool, error) {
	out, err := t.client.GetItem(ctx, &dynamodb.GetItemInput{
		TableName:      aws.String(t.table),
		Key:            t.key(ns, kind),
		ConsistentRead: aws.Bool(true),
	})
	if err != nil {
		return nil, false, errUnreachable(t.table, err)
	}
	if out.Item == nil {
		return nil, false, nil
	}
	return out.Item, true, nil
}

func (t *awsTable) put(ctx context.Context, ns, kind string, attrs map[string]types.AttributeValue) error {
	item := t.key(ns, kind)
	for k, v := range attrs {
		item[k] = v
	}
	_, err := t.client.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(t.table),
		Item:      item,
	})
	if err != nil {
		return errUnreachable(t.table, err)
	}
	return nil
}

func (t *awsTable) del(ctx context.Context, ns, kind string) error {
	_, err := t.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: aws.String(t.table),
		Key:       t.key(ns, kind),
	})
	if err != nil {
		return errUnreachable(t.table, err)
	}
	return nil
}

func (t *awsTable) queryPrefix(ctx context.Context, ns, prefix string) ([]map[string]types.AttributeValue, error) {
	var out []map[string]types.AttributeValue
	var start map[string]types.AttributeValue
	for {
		resp, err := t.client.Query(ctx, &dynamodb.QueryInput{
			TableName:              aws.String(t.table),
			ConsistentRead:         aws.Bool(true),
			KeyConditionExpression: aws.String("#ns = :ns AND begins_with (#k, :p)"),
			ExpressionAttributeNames: map[string]string{
				"#ns": "ns", "#k": "k",
			},
			ExpressionAttributeValues: map[string]types.AttributeValue{
				":ns": &types.AttributeValueMemberS{Value: ns},
				":p":  &types.AttributeValueMemberS{Value: prefix},
			},
			ExclusiveStartKey: start,
		})
		if err != nil {
			return nil, errUnreachable(t.table, err)
		}
		out = append(out, resp.Items...)
		if resp.LastEvaluatedKey == nil {
			return out, nil
		}
		start = resp.LastEvaluatedKey
	}
}

// leaseWrite is the lease's conditional write. DynamoDB faults an
// ExpressionAttributeValues entry or ExpressionAttributeNames alias the
// expressions do not mention — an error only a real table (or a faithful
// emulator) ever shows — so every part rides along only when its own
// expression names it. The epoch bumps on acquisition alone; a renewal
// must not look like a new hold, so `fresh` adorns the acquire write and
// nothing else, and both conditions check the clock with :now so a
// renewal whose heartbeat arrived after its term is lost, not silent.
func (t *awsTable) leaseWrite(ctx context.Context, ns, holder string, expiresAt int64, condition string, fresh bool) error {
	values := map[string]types.AttributeValue{
		":holder": &types.AttributeValueMemberS{Value: holder},
		":exp":    &types.AttributeValueMemberN{Value: strconv.FormatInt(expiresAt, 10)},
		":now":    &types.AttributeValueMemberN{Value: strconv.FormatInt(time.Now().UTC().Unix(), 10)},
	}
	set := "SET #h = :holder, #x = :exp"
	names := map[string]string{"#h": "holder", "#x": "expiresAt"}
	if fresh {
		values[":zero"] = &types.AttributeValueMemberN{Value: "0"}
		values[":one"] = &types.AttributeValueMemberN{Value: "1"}
		set += ", #e = if_not_exists(#e, :zero) + :one"
		names["#e"] = "epoch"
	}
	_, err := t.client.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName:                 aws.String(t.table),
		Key:                       t.key(ns, dynamoRowLease),
		UpdateExpression:          aws.String(set),
		ConditionExpression:       aws.String(condition),
		ExpressionAttributeNames:  names,
		ExpressionAttributeValues: values,
	})
	return err
}

func (t *awsTable) acquireLease(ctx context.Context, ns, holder string, expiresAt int64) (bool, string, error) {
	// Take the lease where it stands unheld, lapsed, or our own.
	err := t.leaseWrite(ctx, ns, holder, expiresAt,
		"attribute_not_exists(#h) OR #h = :holder OR #x < :now", true)
	if err == nil {
		return true, "", nil
	}
	var ae smithy.APIError
	if errors.As(err, &ae) && ae.ErrorCode() == "ConditionalCheckFailedException" {
		held, who := t.leaseHolder(ctx, ns)
		if held {
			return false, who, nil
		}
		return false, "", errUnreachable(t.table, err)
	}
	return false, "", errUnreachable(t.table, err)
}

func (t *awsTable) renewLease(ctx context.Context, ns, holder string, expiresAt int64) (bool, string, error) {
	// Renew where the lease still stands ours and in its term: a
	// heartbeat that arrives after the term has lapsed is a loss, so the
	// next holder's open never races a still-working predecessor.
	err := t.leaseWrite(ctx, ns, holder, expiresAt, "#h = :holder AND #x >= :now", false)
	if err == nil {
		return true, "", nil
	}
	var ae smithy.APIError
	if errors.As(err, &ae) && ae.ErrorCode() == "ConditionalCheckFailedException" {
		held, who := t.leaseHolder(ctx, ns)
		// Our own name on a failed renewal is the lapse, not a rival:
		// answer unnamed, the way Renew words a lapse.
		if held && who != holder {
			return false, who, nil
		}
		return false, "", nil
	}
	return false, "", errUnreachable(t.table, err)
}

// leaseHolder reads who stands on the lease now, for the error that names
// them. An unparseable read answers "unknown" — the refusal stands, the
// name is a courtesy.
func (t *awsTable) leaseHolder(ctx context.Context, ns string) (bool, string) {
	row, ok, err := t.get(ctx, ns, dynamoRowLease)
	if err != nil || !ok {
		return false, ""
	}
	return true, attrStr(row, "holder")
}

func (t *awsTable) releaseLease(ctx context.Context, ns, holder string) {
	_, _ = t.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName:                aws.String(t.table),
		Key:                      t.key(ns, dynamoRowLease),
		ConditionExpression:      aws.String("#h = :holder"),
		ExpressionAttributeNames: map[string]string{"#h": "holder"},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":holder": &types.AttributeValueMemberS{Value: holder},
		},
	})
}

// attrStr / attrNum / attrList read one attribute out of a row, an absent
// or oddly-typed attribute reading as zero.
func attrStr(row map[string]types.AttributeValue, name string) string {
	if s, ok := row[name].(*types.AttributeValueMemberS); ok {
		return s.Value
	}
	return ""
}

func attrNum(row map[string]types.AttributeValue, name string) int64 {
	if n, ok := row[name].(*types.AttributeValueMemberN); ok {
		v, _ := strconv.ParseInt(n.Value, 10, 64)
		return v
	}
	return 0
}

func attrList(row map[string]types.AttributeValue, name string) []string {
	if l, ok := row[name].(*types.AttributeValueMemberSS); ok {
		return l.Value
	}
	return nil
}

func sAttr(v string) types.AttributeValue { return &types.AttributeValueMemberS{Value: v} }
func nAttr(v int64) types.AttributeValue {
	return &types.AttributeValueMemberN{Value: strconv.FormatInt(v, 10)}
}

// stampClock is the stamp a row rewrite carries; a variable so tests can
// tell one write from the next without racing the clock's second.
var stampClock = func() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// dynamoState is one namespace of one table, shared by the backlog and
// the store that work it.
type dynamoState struct {
	tbl dynamoTable
	ns  string
}

func (w *dynamoState) now() int64 { return time.Now().UTC().Unix() }

// --- backlog ---

// dynamoBacklog is the backlog as the namespace's item rows: Load reads
// them in position order, PutAll rewrites the set whole the way the run's
// file rewrite always did.
type dynamoBacklog struct {
	w *dynamoState

	fp string // the fingerprint of the rows the last Load saw
}

func (b *dynamoBacklog) fingerprint(rows []map[string]types.AttributeValue) string {
	var sb strings.Builder
	for _, r := range rows {
		sb.WriteString(attrStr(r, "id"))
		sb.WriteString("\x00")
		sb.WriteString(attrStr(r, "updatedAt"))
		sb.WriteString("\x00")
	}
	return sb.String()
}

// rows reads the item rows in position order.
func (b *dynamoBacklog) rows(ctx context.Context) ([]map[string]types.AttributeValue, error) {
	rows, err := b.w.tbl.queryPrefix(ctx, b.w.ns, dynamoRowItem)
	if err != nil {
		return nil, err
	}
	sortItemsByPos(rows,
		func(r map[string]types.AttributeValue) int64 { return attrNum(r, "pos") },
		func(r map[string]types.AttributeValue) string { return attrStr(r, "id") })
	return rows, nil
}

func (b *dynamoBacklog) Changed() (bool, error) {
	rows, err := b.rows(context.Background())
	if err != nil {
		return false, err
	}
	return b.fingerprint(rows) != b.fp, nil
}

func (b *dynamoBacklog) Load() ([]Item, error) {
	ctx := context.Background()
	rows, err := b.rows(ctx)
	if err != nil {
		return nil, err
	}
	files := make([]fileItem, 0, len(rows))
	for _, r := range rows {
		priority := int(attrNum(r, "priority"))
		files = append(files, fileItem{
			ID:           attrStr(r, "id"),
			Instructions: attrStr(r, "instructions"),
			Workflow:     attrStr(r, "workflow"),
			Dir:          attrStr(r, "dir"),
			Model:        attrStr(r, "model"),
			Tags:         attrList(r, "tags"),
			Priority:     &priority,
		})
	}
	items, err := ParseItems(marshalFiles(files))
	if err != nil {
		return nil, fmt.Errorf("the backlog of namespace %q: %v", b.w.ns, err)
	}
	b.fp = b.fingerprint(rows)
	return items, nil
}

func (b *dynamoBacklog) PutAll(items []fileItem) error {
	return b.putAll(items, nil)
}

// PutAllWithReadds is PutAll with an explicit set of ids being added again.
// Only those ids may clear a removal tombstone; an ordinary stale write must
// never resurrect an item removed through the hosted API.
func (b *dynamoBacklog) PutAllWithReadds(items []fileItem, readds map[string]bool) error {
	return b.putAll(items, readds)
}

func (b *dynamoBacklog) putAll(items []fileItem, readds map[string]bool) error {
	ctx := context.Background()
	have, err := b.rows(ctx)
	if err != nil {
		return err
	}
	current := make(map[string]map[string]types.AttributeValue, len(have))
	for _, row := range have {
		current[attrStr(row, "id")] = row
	}
	keep := map[string]bool{}
	now := stampClock()
	attrsFor := func(i int, f fileItem) map[string]types.AttributeValue {
		return durableItemAttrs(f, i, now)
	}
	tx, transactional := b.w.tbl.(dynamoTransactor)
	if transactional {
		removalRows, err := b.w.tbl.queryPrefix(ctx, b.w.ns, dynamoRowRemoval)
		if err != nil {
			return err
		}
		removals := make(map[string]map[string]types.AttributeValue, len(removalRows))
		for _, row := range removalRows {
			removals[attrStr(row, "id")] = row
		}
		writes := make([]durableWrite, 0, len(items)+len(have)*2)
		for i, f := range items {
			keep[f.ID] = true
			row := current[f.ID]
			var write durableWrite
			if row != nil {
				write = durablePutWrite(dynamoRowItem+f.ID, attrsFor(i, f), row, true)
			} else {
				condition, names, values := durablePutIfAbsent()
				write = durableWrite{kind: dynamoRowItem + f.ID, attrs: attrsFor(i, f), condition: condition, names: names, values: values}
			}
			writes = append(writes, write)
			if readds[f.ID] {
				removal := removals[f.ID]
				if removal != nil {
					writes = append(writes, durableDeleteWrite(dynamoRowRemoval+f.ID, removal, true))
				} else {
					condition, names, _ := durablePutIfAbsent()
					writes = append(writes, durableWrite{delete: true, kind: dynamoRowRemoval + f.ID, condition: condition, names: names})
				}
			} else {
				writes = append(writes, durableRemovalGuard(f.ID))
			}
		}
		for _, row := range have {
			id := attrStr(row, "id")
			if keep[id] {
				continue
			}
			writes = append(writes, durableDeleteWrite(dynamoRowItem+id, row, true))
			condition, names, values := durablePutIfAbsent()
			writes = append(writes, durableWrite{
				kind: dynamoRowRemoval + id,
				attrs: map[string]types.AttributeValue{
					"id": sAttr(id), "removedAt": sAttr(now), "updatedAt": sAttr(now),
					"itemUpdatedAt": sAttr(attrStr(row, "updatedAt")),
				},
				condition: condition, names: names, values: values,
			})
		}
		if err := transactDurableWrites(ctx, tx, b.w.ns, writes); err != nil {
			return durableConditionalConflict(err)
		}
	} else {
		// Lightweight table fakes may not implement transactions. Production
		// DynamoDB always takes the transactional path above.
		for i, f := range items {
			keep[f.ID] = true
			if err := b.w.tbl.put(ctx, b.w.ns, dynamoRowItem+f.ID, attrsFor(i, f)); err != nil {
				return err
			}
		}
		for _, row := range have {
			if id := attrStr(row, "id"); !keep[id] {
				if err := b.w.tbl.del(ctx, b.w.ns, dynamoRowItem+id); err != nil {
					return err
				}
				if err := b.w.tbl.put(ctx, b.w.ns, dynamoRowRemoval+id, map[string]types.AttributeValue{
					"id": sAttr(id), "removedAt": sAttr(now), "updatedAt": sAttr(now),
					"itemUpdatedAt": sAttr(attrStr(row, "updatedAt")),
				}); err != nil {
					return err
				}
			}
		}
		for id := range readds {
			if readds[id] {
				if err := b.w.tbl.del(ctx, b.w.ns, dynamoRowRemoval+id); err != nil {
					return err
				}
			}
		}
	}
	fresh, err := b.rows(ctx)
	if err != nil {
		return err
	}
	b.fp = b.fingerprint(fresh)
	return nil
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func (b *dynamoBacklog) PendingAborts() ([]string, error) {
	rows, err := b.w.tbl.queryPrefix(context.Background(), b.w.ns, dynamoRowAbort)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, attrStr(r, "id"))
	}
	sort.Strings(ids)
	return ids, nil
}

func (b *dynamoBacklog) AskAbort(id string) error {
	return b.w.tbl.put(context.Background(), b.w.ns, dynamoRowAbort+id, map[string]types.AttributeValue{
		"id":          sAttr(id),
		"requestedAt": sAttr(stampClock()),
	})
}

func (b *dynamoBacklog) TakeAbort(id string) error {
	return b.w.tbl.del(context.Background(), b.w.ns, dynamoRowAbort+id)
}

// --- store ---

// dynamoStore is the shared state's store: the records as state rows,
// the kept logs as scratch files the launchers open, mirrored to the log
// objects store where the section names a bucket, and the lease the run
// heartbeats every pass.
type dynamoStore struct {
	w       *dynamoState
	scratch string
	mirror  logObjectStore // nil where the logs stand only in scratch

	holder   string
	attempts *DynamoAttemptStore

	mu     sync.Mutex
	synced map[string]string // scratch path -> size@modtime the last Sync pushed
}

// newHolder names this factory on the lease: host, pid and a random tail,
// so two processes on one machine and one on two machines all read
// distinctly in the refusal.
func newHolder() string {
	host, _ := os.Hostname()
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s:%d:%x", host, os.Getpid(), b)
}

func (s *dynamoStore) LogPath(id string) string {
	return filepath.Join(s.scratch, id+".log")
}

func (s *dynamoStore) StepLogPath(id, step string) string {
	return filepath.Join(s.scratch, id, step+".log")
}

// AttemptStore returns the durable asynchronous attempt boundary. The store
// owns no separate in-memory attempt view: every call goes to the table.
func (s *dynamoStore) AttemptStore() AttemptStore { return s.attempts }

func (s *dynamoStore) Load() (map[string]ItemState, error) {
	rows, err := s.w.tbl.queryPrefix(context.Background(), s.w.ns, dynamoRowState)
	if err != nil {
		return nil, err
	}
	out := map[string]ItemState{}
	for _, r := range rows {
		var st ItemState
		if err := json.Unmarshal([]byte(attrStr(r, "doc")), &st); err != nil {
			return nil, fmt.Errorf("the record for item %q in namespace %q is not a record: %v", attrStr(r, "id"), s.w.ns, err)
		}
		if st.AttemptID == "" {
			st.AttemptID = attrStr(r, "attemptId")
		}
		if st.ClaimID == "" {
			st.ClaimID = attrStr(r, "claimId")
		}
		out[attrStr(r, "id")] = st
	}
	return out, nil
}

func (s *dynamoStore) Save(items map[string]ItemState) error {
	if items == nil {
		items = map[string]ItemState{}
	}
	ctx := context.Background()
	have, err := s.w.tbl.queryPrefix(ctx, s.w.ns, dynamoRowState)
	if err != nil {
		return err
	}
	current := make(map[string]map[string]types.AttributeValue, len(have))
	for _, row := range have {
		current[attrStr(row, "id")] = row
	}
	now := stampClock()
	attrsFor := func(id string, st ItemState) (map[string]types.AttributeValue, error) {
		return durableStateAttrsForAttempt(id, st, now, st.AttemptID)
	}
	canWrite := func(id string, st ItemState, row map[string]types.AttributeValue) (bool, error) {
		if s.attempts == nil {
			return true, nil
		}
		currentAttempt := attrStr(row, "attemptId")
		if st.State == StateRunning && currentAttempt != "" {
			if st.AttemptID != "" && st.AttemptID != currentAttempt {
				return false, nil
			}
			_, found, err := s.w.tbl.get(ctx, s.w.ns, dynamoRowAttempt+currentAttempt)
			if err != nil {
				return false, err
			}
			if found {
				// The API owns this record after the claim. In particular, an
				// older running snapshot must not overwrite its completion.
				return false, nil
			}
		}
		if row == nil && st.AttemptID != "" {
			// Do not recreate an asynchronous record after a retry or removal
			// deleted it; only BeginAttempt may create that identity.
			return false, nil
		}
		if row != nil && currentAttempt != "" && st.AttemptID != "" && currentAttempt != st.AttemptID {
			return false, nil
		}
		return true, nil
	}
	tx, transactional := s.w.tbl.(dynamoTransactor)
	if !transactional {
		for id, st := range items {
			allowed, err := canWrite(id, st, current[id])
			if err != nil {
				return err
			}
			if !allowed {
				continue
			}
			attrs, err := attrsFor(id, st)
			if err != nil {
				return err
			}
			if err := s.w.tbl.put(ctx, s.w.ns, dynamoRowState+id, attrs); err != nil {
				return err
			}
		}
		for _, row := range have {
			id := attrStr(row, "id")
			if id == "" {
				continue
			}
			if _, ok := items[id]; ok {
				continue
			}
			if s.attempts != nil && attrStr(row, "attemptId") != "" {
				attempt, found, err := s.w.tbl.get(ctx, s.w.ns, dynamoRowAttempt+attrStr(row, "attemptId"))
				if err != nil {
					return err
				}
				if found {
					var record AttemptRecord
					if json.Unmarshal([]byte(attrStr(attempt, "doc")), &record) == nil && record.Status == AttemptStatusActive {
						continue
					}
				}
			}
			if err := s.w.tbl.del(ctx, s.w.ns, dynamoRowState+id); err != nil {
				return err
			}
		}
		return nil
	}

	writes := make([]durableWrite, 0, len(items)+len(have))
	for id, st := range items {
		row := current[id]
		allowed, err := canWrite(id, st, row)
		if err != nil || !allowed {
			if err != nil {
				return err
			}
			continue
		}
		attrs, err := attrsFor(id, st)
		if err != nil {
			return err
		}
		var write durableWrite
		if row != nil {
			write = durablePutWrite(dynamoRowState+id, attrs, row, true)
		} else {
			condition, names, values := durablePutIfAbsent()
			write = durableWrite{kind: dynamoRowState + id, attrs: attrs, condition: condition, names: names, values: values}
		}
		durableAttemptCondition(&write, attrStr(row, "attemptId"))
		writes = append(writes, write, durableRemovalGuard(id))
	}
	for _, row := range have {
		id := attrStr(row, "id")
		if id == "" {
			continue
		}
		if _, ok := items[id]; ok {
			continue
		}
		currentAttempt := attrStr(row, "attemptId")
		if s.attempts != nil && currentAttempt != "" {
			attempt, found, err := s.w.tbl.get(ctx, s.w.ns, dynamoRowAttempt+currentAttempt)
			if err != nil {
				return err
			}
			if found {
				var record AttemptRecord
				if json.Unmarshal([]byte(attrStr(attempt, "doc")), &record) == nil && record.Status == AttemptStatusActive {
					continue
				}
			}
		}
		write := durableDeleteWrite(dynamoRowState+id, row, true)
		durableAttemptCondition(&write, currentAttempt)
		writes = append(writes, write)
	}
	if len(writes) > 0 {
		if err := transactDurableWrites(ctx, tx, s.w.ns, writes); err != nil {
			return durableConditionalConflict(err)
		}
	}
	return nil
}

// ReadLog is the kept output: the scratch where the launcher wrote it,
// the durable mirror where this machine has never seen it — so a
// state opened on a new host still answers the log.
func (s *dynamoStore) ReadLog(id string) (string, bool, error) {
	if data, err := os.ReadFile(s.LogPath(id)); err == nil {
		return string(data), true, nil
	} else if !os.IsNotExist(err) {
		return "", false, fmt.Errorf("reading the output kept for item %q: %v", id, err)
	}
	if s.mirror == nil {
		return "", false, nil
	}
	return s.mirror.fetch(context.Background(), id+".log")
}

func (s *dynamoStore) ReadStepLog(id, step string) (string, bool, error) {
	if data, err := os.ReadFile(s.StepLogPath(id, step)); err == nil {
		return string(data), true, nil
	} else if !os.IsNotExist(err) {
		return "", false, fmt.Errorf("reading the output kept for item %q's step %q: %v", id, step, err)
	}
	if s.mirror == nil {
		return "", false, nil
	}
	return s.mirror.fetch(context.Background(), id+"/"+step+".log")
}

// AppendLog moves bytes to the end of the item's kept scratch log,
// materialising it from the durable mirror first where this host has
// never held it.
func (s *dynamoStore) AppendLog(id string, data []byte) error {
	path := s.LogPath(id)
	if _, err := os.Stat(path); os.IsNotExist(err) && s.mirror != nil {
		if kept, ok, ferr := s.mirror.fetch(context.Background(), id+".log"); ferr == nil && ok {
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
				_ = os.WriteFile(path, []byte(kept), 0o600)
			}
		}
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(data)
	return err
}

func (s *dynamoStore) DeleteLogs(id string) error {
	if err := os.Remove(s.LogPath(id)); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.RemoveAll(filepath.Join(s.scratch, id)); err != nil {
		return err
	}
	if s.mirror != nil {
		if err := s.mirror.deletePrefix(context.Background(), id+".log"); err != nil {
			return err
		}
		if err := s.mirror.deletePrefix(context.Background(), id+"/"); err != nil {
			return err
		}
	}
	return nil
}

// Sync pushes the scratch logs that changed to the durable mirror. The
// comparison is size against modtime, so an unchanged log costs a stat
// and no PUT; a launch that wrote nothing mirrors nothing.
func (s *dynamoStore) Sync() error {
	if s.mirror == nil {
		return nil
	}
	ctx := context.Background()
	var walkErr error
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = filepath.Walk(s.scratch, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil // a scratch we cannot walk today is not the run's to fail on
		}
		if info.IsDir() || !strings.HasSuffix(path, ".log") {
			return nil
		}
		key := info.Name()
		if rel, rerr := filepath.Rel(s.scratch, path); rerr == nil {
			key = filepath.ToSlash(rel)
		}
		mark := fmt.Sprintf("%d@%d", info.Size(), info.ModTime().UnixNano())
		if s.synced[path] == mark {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		if perr := s.mirror.put(ctx, key, string(data)); perr != nil {
			walkErr = perr
			return filepath.SkipAll
		}
		s.synced[path] = mark
		return nil
	})
	return walkErr
}

func (s *dynamoStore) Renew() error {
	ok, who, err := s.w.tbl.renewLease(context.Background(), s.w.ns, s.holder, s.w.now()+LeaseSeconds)
	if err != nil {
		return err
	}
	if !ok {
		if who == "" {
			return fmt.Errorf("the lease on backlog %s is gone — it lapsed or was taken up: this run will stop admitting work", s.w.ns)
		}
		return fmt.Errorf("the lease on backlog %s is lost: another factory (%s) holds it now — this run will stop admitting work", s.w.ns, who)
	}
	return nil
}

func (s *dynamoStore) Close() {
	// Best-effort: give the lease back so a waiting factory needs no
	// lapse to start. A lost lease was already someone else's to take.
	s.w.tbl.releaseLease(context.Background(), s.w.ns, s.holder)
}

// openDynamoState opens the shared state: the table and its
// lease — the lease is the verify of the table and the claim at once —
// then the scratch the launchers write to and the durable log mirror
// where the section names a bucket. A backlog another factory holds is a
// refusal naming its holder; a table or bucket that cannot be reached is
// a refusal naming the fix; nothing is created.
func openDynamoState(ctx context.Context, itemsPath string, cfg *StateConfig) (*OpenedState, error) {
	tbl, err := newDynamoTable(ctx, cfg.Table)
	if err != nil {
		return nil, err
	}
	w := &dynamoState{tbl: tbl, ns: cfg.Namespace}

	// The lease first: it is the open's verify of the table itself, and
	// the claim is the thing a second factory collides with — the
	// scratch and the mirror are this host's own affairs, and a mirror
	// that cannot be worked must not let the claim stand.
	holder := newHolder()
	ok, who, err := tbl.acquireLease(ctx, cfg.Namespace, holder, time.Now().UTC().Unix()+LeaseSeconds)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("another factory (%s) is working backlog %s — stop it, or wait for its lease to lapse", who, cfg.Namespace)
	}

	scratch := cfg.Scratch
	if scratch == "" {
		scratch = filepath.Join(os.TempDir(), "spinloop-factory", sanitizeNamespace(cfg.Namespace))
	}
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		tbl.releaseLease(ctx, cfg.Namespace, holder)
		return nil, fmt.Errorf("opening the scratch for backlog %s: %v", cfg.Namespace, err)
	}

	var mirror logObjectStore
	if cfg.LogsBucket != "" {
		mirror, err = newLogObjects(ctx, cfg.LogsBucket, cfg.LogPrefix())
		if err != nil {
			tbl.releaseLease(ctx, cfg.Namespace, holder)
			return nil, err
		}
	}

	attempts := NewDynamoAttemptStore(tbl, cfg.Namespace, mirror, nil)
	store := &dynamoStore{w: w, scratch: scratch, mirror: mirror, holder: holder, attempts: attempts, synced: map[string]string{}}
	if err := recoverStore(store); err != nil {
		store.Close()
		return nil, err
	}

	backlog := &dynamoBacklog{w: w}
	if _, err := backlog.Load(); err != nil {
		store.Close()
		return nil, err
	}

	opened := &OpenedState{
		Backlog: backlog,
		Store:   store,
		Addr:    fmt.Sprintf("dynamodb://%s/%s", cfg.Table, cfg.Namespace),
	}
	if mirror != nil {
		opened.LogsMirror = fmt.Sprintf("s3://%s/%s", cfg.LogsBucket, cfg.LogPrefix())
	}
	return opened, nil
}

// sanitizeNamespace makes a namespace into one safe scratch directory
// name: letters, digits, dots and dashes survive, the rest become dashes.
func sanitizeNamespace(ns string) string {
	var b strings.Builder
	for _, r := range ns {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	if b.Len() == 0 {
		return "state"
	}
	return b.String()
}

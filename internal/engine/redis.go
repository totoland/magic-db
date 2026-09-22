package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/totoland/sqlmcp/internal/store"
)

// Redis is exposed with this model:
//   - schema  = "dbN" (logical database)
//   - table   = key namespace: the part of the key before the first ':' ("(no prefix)" for
//     keys without one, "(all keys)" for the whole keyspace)
//   - row     = one key with columns key, type, ttl, length, value (value is a bounded preview)
//   - query   = one command per line, e.g. `HGETALL user:1`
const (
	redisScanCap      = 20000 // max keys examined per browse/list call
	redisValueBytes   = 4096  // string preview cap
	redisValueItems   = 100   // hash/list/set/zset preview cap
	redisStreamItems  = 20
	redisAllKeys      = "(all keys)"
	redisNoPrefix     = "(no prefix)"
	redisTypeNS       = "NAMESPACE"
	redisTypeKeyspace = "KEYSPACE"
)

var redisColumns = []ColumnInfo{
	{Name: "key", Type: "string", Nullable: false, PK: true},
	{Name: "type", Type: "string", Nullable: false},
	{Name: "ttl", Type: "integer (seconds)", Nullable: true},
	{Name: "length", Type: "integer", Nullable: true},
	{Name: "value", Type: "json (preview)", Nullable: true},
}

type redisSource struct {
	opts *redis.Options
}

func openRedis(c store.Connection) (*redisSource, error) {
	var opts *redis.Options
	if strings.TrimSpace(c.DSN) != "" {
		o, err := redis.ParseURL(strings.TrimSpace(c.DSN))
		if err != nil {
			return nil, fmt.Errorf("redis DSN: %w", err)
		}
		opts = o
	} else {
		db := 0
		if d := strings.TrimSpace(c.Database); d != "" {
			n, err := strconv.Atoi(strings.TrimPrefix(strings.ToLower(d), "db"))
			if err != nil || n < 0 {
				return nil, fmt.Errorf("redis database must be a number (0-15), got %q", c.Database)
			}
			db = n
		}
		opts = &redis.Options{
			Addr:     net.JoinHostPort(orDefault(c.Host, "127.0.0.1"), strconv.Itoa(orDefaultInt(c.Port, 6379))),
			Username: c.User,
			Password: c.Password,
			DB:       db,
		}
	}
	opts.DialTimeout = 8 * time.Second
	opts.ReadTimeout = 30 * time.Second
	opts.MaxRetries = 1
	s := &redisSource{opts: opts}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := s.Ping(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// client returns a fresh client bound to db (or the connection default when db < 0).
func (s *redisSource) client(db int) *redis.Client {
	o := *s.opts
	if db >= 0 {
		o.DB = db
	}
	return redis.NewClient(&o)
}

func (s *redisSource) Close() error { return nil }

func (s *redisSource) Ping(ctx context.Context) error {
	cl := s.client(-1)
	defer cl.Close()
	return cl.Ping(ctx).Err()
}

func (s *redisSource) dbOf(schema string) (int, error) {
	schema = strings.TrimSpace(strings.ToLower(schema))
	if schema == "" {
		return s.opts.DB, nil
	}
	n, err := strconv.Atoi(strings.TrimPrefix(schema, "db"))
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid redis database %q (expected db0..db15)", schema)
	}
	return n, nil
}

// populatedDBs parses INFO keyspace ("db0:keys=12,expires=0,avg_ttl=0").
func (s *redisSource) populatedDBs(ctx context.Context) ([]int, error) {
	cl := s.client(-1)
	defer cl.Close()
	seen := map[int]bool{s.opts.DB: true}
	if info, err := cl.Info(ctx, "keyspace").Result(); err == nil {
		for _, line := range strings.Split(info, "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(line, "db") {
				continue
			}
			if n, err := strconv.Atoi(strings.TrimPrefix(strings.SplitN(line, ":", 2)[0], "db")); err == nil {
				seen[n] = true
			}
		}
	} else {
		// INFO may be disabled (ACL) or unsupported (proxies, miniredis): probe the standard 16 dbs.
		for n := 0; n < 16; n++ {
			c := s.client(n)
			size, err := c.DBSize(ctx).Result()
			c.Close()
			if err == nil && size > 0 {
				seen[n] = true
			}
		}
	}
	dbs := make([]int, 0, len(seen))
	for n := range seen {
		dbs = append(dbs, n)
	}
	sort.Ints(dbs)
	return dbs, nil
}

func (s *redisSource) ListTables(ctx context.Context) ([]TableInfo, error) {
	dbs, err := s.populatedDBs(ctx)
	if err != nil {
		return nil, err
	}
	out := []TableInfo{}
	for _, db := range dbs {
		cl := s.client(db)
		keys, _, err := scanKeys(ctx, cl, "*", "", redisScanCap)
		cl.Close()
		if err != nil {
			return nil, err
		}
		schema := "db" + strconv.Itoa(db)
		out = append(out, TableInfo{Schema: schema, Name: redisAllKeys, Type: redisTypeKeyspace})
		ns := map[string]int{}
		for _, k := range keys {
			if i := strings.Index(k, ":"); i > 0 {
				ns[k[:i]]++
			} else {
				ns[redisNoPrefix]++
			}
		}
		names := make([]string, 0, len(ns))
		for n := range ns {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			out = append(out, TableInfo{Schema: schema, Name: n, Type: redisTypeNS})
		}
	}
	return out, nil
}

func (s *redisSource) ListSchemaColumns(ctx context.Context) ([]SchemaColumn, error) {
	tables, err := s.ListTables(ctx)
	if err != nil {
		return nil, err
	}
	out := []SchemaColumn{}
	for _, t := range tables {
		for _, c := range redisColumns {
			out = append(out, SchemaColumn{Schema: t.Schema, Table: t.Name, Name: c.Name, Type: c.Type})
		}
	}
	return out, nil
}

func (s *redisSource) DescribeTable(_ context.Context, _, _ string) ([]ColumnInfo, error) {
	return append([]ColumnInfo(nil), redisColumns...), nil
}

func (s *redisSource) ListIndexes(_ context.Context, _, _ string) ([]IndexInfo, error) {
	return []IndexInfo{}, nil
}

// patternFor maps a namespace table name to a SCAN MATCH glob (and whether to keep
// only keys without a ':' separator).
func patternFor(table string) (match string, noPrefixOnly bool) {
	switch table {
	case "", redisAllKeys, "*":
		return "*", false
	case redisNoPrefix:
		return "*", true
	default:
		return globEscape(table) + ":*", false
	}
}

func globEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`*?[]\`, r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// scanKeys iterates SCAN until exhausted or cap is hit. keyType narrows with SCAN TYPE.
func scanKeys(ctx context.Context, cl *redis.Client, match, keyType string, cap int) ([]string, bool, error) {
	var (
		cursor uint64
		keys   []string
	)
	for {
		var (
			batch []string
			err   error
		)
		if keyType != "" {
			batch, cursor, err = cl.ScanType(ctx, cursor, match, 1000, keyType).Result()
		} else {
			batch, cursor, err = cl.Scan(ctx, cursor, match, 1000).Result()
		}
		if err != nil {
			return nil, false, err
		}
		keys = append(keys, batch...)
		if cursor == 0 {
			return keys, false, nil
		}
		if len(keys) >= cap {
			return keys[:cap], true, nil
		}
	}
}

type redisKey struct {
	Key    string
	Type   string
	TTL    any // seconds, nil when no expiry
	Length any
	Value  any
}

func (s *redisSource) FetchRows(ctx context.Context, req RowsRequest) (RowsResult, error) {
	db, err := s.dbOf(req.Schema)
	if err != nil {
		return RowsResult{}, err
	}
	limit, offset := normalizeLimit(req.Limit, req.Offset)
	allowed := map[string]bool{}
	for _, c := range redisColumns {
		allowed[c.Name] = true
	}
	var scanType string
	for _, f := range req.Filters {
		if !allowed[f.Column] {
			return RowsResult{}, fmt.Errorf("unknown column %q", f.Column)
		}
		if !validOp(f.Op) {
			return RowsResult{}, fmt.Errorf("unsupported operator %q", f.Op)
		}
		if f.Column == "value" || f.Column == "length" {
			return RowsResult{}, fmt.Errorf("filtering on %q is not supported for Redis (values are fetched per page); filter on key, type or ttl", f.Column)
		}
		if f.Column == "type" && f.Op == "=" {
			scanType = strings.ToLower(strings.TrimSpace(f.Value))
		}
	}
	if req.OrderBy != "" && !allowed[req.OrderBy] {
		return RowsResult{}, fmt.Errorf("unknown sort column %q", req.OrderBy)
	}
	if req.OrderBy == "value" || req.OrderBy == "length" {
		return RowsResult{}, fmt.Errorf("sorting by %q is not supported for Redis", req.OrderBy)
	}

	cl := s.client(db)
	defer cl.Close()
	start := time.Now()
	match, noPrefixOnly := patternFor(req.Table)
	keys, capped, err := scanKeys(ctx, cl, match, scanType, redisScanCap)
	if err != nil {
		return RowsResult{}, err
	}
	if noPrefixOnly {
		kept := keys[:0]
		for _, k := range keys {
			if !strings.Contains(k, ":") {
				kept = append(kept, k)
			}
		}
		keys = kept
	}

	// Key-only filters are cheap; type/ttl need a round trip per key (pipelined).
	entries := make([]redisKey, 0, len(keys))
	for _, k := range keys {
		entries = append(entries, redisKey{Key: k})
	}
	needMeta := req.OrderBy == "type" || req.OrderBy == "ttl"
	for _, f := range req.Filters {
		if f.Column == "type" || f.Column == "ttl" {
			needMeta = true
		}
	}
	if needMeta {
		if err := loadMeta(ctx, cl, entries); err != nil {
			return RowsResult{}, err
		}
	}
	filtered := entries[:0]
	for _, e := range entries {
		ok := true
		for _, f := range req.Filters {
			var actual any
			switch f.Column {
			case "key":
				actual = e.Key
			case "type":
				actual = e.Type
			case "ttl":
				actual = e.TTL
			}
			if !matchFilter(f, actual) {
				ok = false
				break
			}
		}
		if ok {
			filtered = append(filtered, e)
		}
	}
	entries = filtered

	orderBy := req.OrderBy
	if orderBy == "" {
		orderBy = "key"
	}
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		var less bool
		switch orderBy {
		case "type":
			less = a.Type < b.Type || (a.Type == b.Type && a.Key < b.Key)
		case "ttl":
			ai, bi := ttlSortKey(a.TTL), ttlSortKey(b.TTL)
			less = ai < bi || (ai == bi && a.Key < b.Key)
		default:
			less = a.Key < b.Key
		}
		if req.Desc {
			return !less && !(a.Key == b.Key && a.Type == b.Type)
		}
		return less
	})

	total := len(entries)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	page := entries[offset:end]
	if !needMeta {
		if err := loadMeta(ctx, cl, page); err != nil {
			return RowsResult{}, err
		}
	}
	if err := loadValues(ctx, cl, page); err != nil {
		return RowsResult{}, err
	}

	res := RowsResult{
		Columns: []string{"key", "type", "ttl", "length", "value"},
		Rows:    make([]map[string]any, 0, len(page)),
		Total:   int64(total),
		Limit:   limit,
		Offset:  offset,
	}
	for _, e := range page {
		res.Rows = append(res.Rows, map[string]any{"key": e.Key, "type": e.Type, "ttl": e.TTL, "length": e.Length, "value": e.Value})
	}
	res.RowCount = len(res.Rows)
	res.DurationMS = time.Since(start).Milliseconds()
	res.SQL = fmt.Sprintf("SCAN 0 MATCH %s COUNT 1000  -- db%d, %d keys scanned", match, db, len(keys))
	if capped {
		res.SQL += fmt.Sprintf(" (capped at %d; totals are approximate)", redisScanCap)
	}
	return res, nil
}

func ttlSortKey(v any) int64 {
	if v == nil {
		return 1<<62 - 1 // no expiry sorts last
	}
	n, _ := v.(int64)
	return n
}

// loadMeta fills Type and TTL via a pipeline (TYPE + PTTL per key).
func loadMeta(ctx context.Context, cl *redis.Client, entries []redisKey) error {
	const batch = 500
	for i := 0; i < len(entries); i += batch {
		end := i + batch
		if end > len(entries) {
			end = len(entries)
		}
		pipe := cl.Pipeline()
		types := make([]*redis.StatusCmd, 0, end-i)
		ttls := make([]*redis.Cmd, 0, end-i)
		for _, e := range entries[i:end] {
			types = append(types, pipe.Type(ctx, e.Key))
			ttls = append(ttls, pipe.Do(ctx, "PTTL", e.Key))
		}
		if _, err := pipe.Exec(ctx); err != nil && err != redis.Nil {
			return err
		}
		for j := range entries[i:end] {
			e := &entries[i+j]
			e.Type = types[j].Val()
			if ms, err := ttls[j].Int64(); err == nil && ms >= 0 {
				e.TTL = ms / 1000
			} else {
				e.TTL = nil
			}
		}
	}
	return nil
}

// loadValues fills Length and a bounded Value preview for each key based on its type.
func loadValues(ctx context.Context, cl *redis.Client, entries []redisKey) error {
	for i := range entries {
		e := &entries[i]
		var err error
		switch e.Type {
		case "string":
			var n int64
			n, err = cl.StrLen(ctx, e.Key).Result()
			e.Length = n
			if err == nil {
				var v string
				if n > redisValueBytes {
					v, err = cl.GetRange(ctx, e.Key, 0, redisValueBytes-1).Result()
					v += fmt.Sprintf("… (%d more bytes)", n-redisValueBytes)
				} else {
					v, err = cl.Get(ctx, e.Key).Result()
				}
				e.Value = v
			}
		case "hash":
			var n int64
			n, err = cl.HLen(ctx, e.Key).Result()
			e.Length = n
			if err == nil {
				if n <= redisValueItems {
					var m map[string]string
					m, err = cl.HGetAll(ctx, e.Key).Result()
					e.Value = m
				} else {
					var flat []string
					flat, _, err = cl.HScan(ctx, e.Key, 0, "", redisValueItems).Result()
					m := map[string]string{}
					for k := 0; k+1 < len(flat); k += 2 {
						m[flat[k]] = flat[k+1]
					}
					e.Value = m
				}
			}
		case "list":
			var n int64
			n, err = cl.LLen(ctx, e.Key).Result()
			e.Length = n
			if err == nil {
				var items []string
				items, err = cl.LRange(ctx, e.Key, 0, redisValueItems-1).Result()
				e.Value = items
			}
		case "set":
			var n int64
			n, err = cl.SCard(ctx, e.Key).Result()
			e.Length = n
			if err == nil {
				var items []string
				items, _, err = cl.SScan(ctx, e.Key, 0, "", redisValueItems).Result()
				sort.Strings(items)
				e.Value = items
			}
		case "zset":
			var n int64
			n, err = cl.ZCard(ctx, e.Key).Result()
			e.Length = n
			if err == nil {
				var zs []redis.Z
				zs, err = cl.ZRangeWithScores(ctx, e.Key, 0, redisValueItems-1).Result()
				items := make([]map[string]any, 0, len(zs))
				for _, z := range zs {
					items = append(items, map[string]any{"member": z.Member, "score": z.Score})
				}
				e.Value = items
			}
		case "stream":
			var n int64
			n, err = cl.XLen(ctx, e.Key).Result()
			e.Length = n
			if err == nil {
				var msgs []redis.XMessage
				msgs, err = cl.XRangeN(ctx, e.Key, "-", "+", redisStreamItems).Result()
				items := make([]map[string]any, 0, len(msgs))
				for _, m := range msgs {
					items = append(items, map[string]any{"id": m.ID, "values": m.Values})
				}
				e.Value = items
			}
		case "ReJSON-RL":
			var v any
			v, err = cl.Do(ctx, "JSON.GET", e.Key).Result()
			if s, ok := v.(string); ok {
				var parsed any
				if json.Unmarshal([]byte(s), &parsed) == nil {
					v = parsed
				}
			}
			e.Value = v
		default:
			// unknown module type or key vanished ("none"): leave value empty
		}
		if err != nil && err != redis.Nil {
			// Type changed or key expired between SCAN and fetch; degrade gracefully.
			e.Value = map[string]any{"error": err.Error()}
		}
	}
	return nil
}

// ---- commands ----

// redisReadOnly lists commands that never modify data. Everything else is treated
// as a write and gated behind allowWrite. Sub-command aware where it matters.
var redisReadOnly = map[string]bool{
	"GET": true, "MGET": true, "GETRANGE": true, "SUBSTR": true, "STRLEN": true, "GETBIT": true, "BITCOUNT": true, "BITPOS": true, "BITFIELD_RO": true,
	"EXISTS": true, "TYPE": true, "TTL": true, "PTTL": true, "EXPIRETIME": true, "PEXPIRETIME": true, "OBJECT": true, "MEMORY": true, "DUMP": true,
	"RANDOMKEY": true, "KEYS": true, "SCAN": true, "DBSIZE": true, "INFO": true, "PING": true, "ECHO": true, "TIME": true, "LASTSAVE": true,
	"COMMAND": true, "SELECT": true, "HELLO": true, "ROLE": true, "SLOWLOG": true, "LATENCY": true, "LOLWUT": true, "PUBSUB": true,
	"HGET": true, "HMGET": true, "HGETALL": true, "HKEYS": true, "HVALS": true, "HLEN": true, "HEXISTS": true, "HSCAN": true, "HSTRLEN": true, "HRANDFIELD": true,
	"LRANGE": true, "LLEN": true, "LINDEX": true, "LPOS": true,
	"SMEMBERS": true, "SCARD": true, "SISMEMBER": true, "SMISMEMBER": true, "SSCAN": true, "SRANDMEMBER": true, "SINTER": true, "SUNION": true, "SDIFF": true, "SINTERCARD": true,
	"ZRANGE": true, "ZRANGEBYSCORE": true, "ZRANGEBYLEX": true, "ZREVRANGE": true, "ZREVRANGEBYSCORE": true, "ZREVRANGEBYLEX": true, "ZCARD": true, "ZCOUNT": true,
	"ZLEXCOUNT": true, "ZSCORE": true, "ZMSCORE": true, "ZRANK": true, "ZREVRANK": true, "ZSCAN": true, "ZRANDMEMBER": true, "ZINTER": true, "ZUNION": true, "ZDIFF": true, "ZINTERCARD": true,
	"XRANGE": true, "XREVRANGE": true, "XLEN": true, "XINFO": true, "XREAD": true, "XPENDING": true,
	"PFCOUNT": true, "GEOPOS": true, "GEODIST": true, "GEOHASH": true, "GEOSEARCH": true, "GEORADIUS_RO": true, "GEORADIUSBYMEMBER_RO": true,
	"SORT_RO": true, "EVAL_RO": true, "EVALSHA_RO": true, "FCALL_RO": true, "WAIT": true,
	"JSON.GET": true, "JSON.MGET": true, "JSON.TYPE": true, "JSON.STRLEN": true, "JSON.ARRLEN": true, "JSON.OBJKEYS": true, "JSON.OBJLEN": true, "JSON.RESP": true, "JSON.ARRINDEX": true,
	"FT.SEARCH": true, "FT.AGGREGATE": true, "FT.INFO": true, "FT._LIST": true, "FT.EXPLAIN": true, "FT.TAGVALS": true,
	"TS.GET": true, "TS.MGET": true, "TS.RANGE": true, "TS.REVRANGE": true, "TS.MRANGE": true, "TS.MREVRANGE": true, "TS.INFO": true, "TS.QUERYINDEX": true,
	"BF.EXISTS": true, "BF.MEXISTS": true, "BF.INFO": true, "CF.EXISTS": true, "CF.INFO": true, "TOPK.LIST": true, "TOPK.QUERY": true, "TOPK.INFO": true,
}

// Commands that would block the connection or stream forever; never run them here.
var redisUnsupported = map[string]bool{"SUBSCRIBE": true, "PSUBSCRIBE": true, "SSUBSCRIBE": true, "MONITOR": true, "SYNC": true, "PSYNC": true, "QUIT": true, "RESET": true}

var redisReadOnlySub = map[string]map[string]bool{
	"CONFIG":   {"GET": true},
	"CLIENT":   {"LIST": true, "INFO": true, "ID": true, "GETNAME": true, "GETREDIR": true, "TRACKINGINFO": true},
	"SCRIPT":   {"EXISTS": true},
	"FUNCTION": {"LIST": true, "DUMP": true, "STATS": true},
	"ACL":      {"LIST": true, "WHOAMI": true, "CAT": true, "GETUSER": true, "USERS": true, "LOG": true},
	"CLUSTER":  {"INFO": true, "NODES": true, "SLOTS": true, "SHARDS": true, "KEYSLOT": true, "COUNTKEYSINSLOT": true, "GETKEYSINSLOT": true},
	"XINFO":    {"STREAM": true, "GROUPS": true, "CONSUMERS": true, "HELP": true},
	"MEMORY":   {"USAGE": true, "STATS": true, "DOCTOR": true, "HELP": true, "MALLOC-STATS": true},
	"OBJECT":   {"ENCODING": true, "FREQ": true, "IDLETIME": true, "REFCOUNT": true, "HELP": true},
}

// IsRedisMutating reports whether a parsed command may modify data or server state.
func IsRedisMutating(args []string) bool {
	if len(args) == 0 {
		return false
	}
	cmd := strings.ToUpper(args[0])
	if subs, ok := redisReadOnlySub[cmd]; ok {
		return len(args) < 2 || !subs[strings.ToUpper(args[1])]
	}
	if cmd == "SORT" {
		for _, a := range args[1:] {
			if strings.EqualFold(a, "STORE") {
				return true
			}
		}
		return false
	}
	return !redisReadOnly[cmd]
}

// splitRedisArgs splits a command line the way redis-cli does: whitespace separated,
// with "double" (backslash escapes) and 'single' quoted arguments.
func splitRedisArgs(line string) ([]string, error) {
	var (
		args []string
		cur  strings.Builder
		in   = false
		q    byte
	)
	flush := func() {
		if in {
			args = append(args, cur.String())
			cur.Reset()
			in = false
		}
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case q != 0:
			if c == q {
				q = 0
				continue
			}
			if q == '"' && c == '\\' && i+1 < len(line) {
				i++
				switch line[i] {
				case 'n':
					cur.WriteByte('\n')
				case 't':
					cur.WriteByte('\t')
				case 'r':
					cur.WriteByte('\r')
				default:
					cur.WriteByte(line[i])
				}
				continue
			}
			cur.WriteByte(c)
		case c == '"' || c == '\'':
			q = c
			in = true
		case c == ' ' || c == '\t':
			flush()
		default:
			in = true
			cur.WriteByte(c)
		}
	}
	if q != 0 {
		return nil, fmt.Errorf("unbalanced quotes in %q", line)
	}
	flush()
	return args, nil
}

func (s *redisSource) Execute(ctx context.Context, text string, maxRows int, allowWrite bool) (QueryResult, error) {
	if maxRows <= 0 || maxRows > 5000 {
		maxRows = 500
	}
	var cmds [][]string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "--") {
			continue
		}
		args, err := splitRedisArgs(line)
		if err != nil {
			return QueryResult{}, err
		}
		if len(args) > 0 {
			cmds = append(cmds, args)
		}
	}
	if len(cmds) == 0 {
		return QueryResult{}, fmt.Errorf("command is empty")
	}
	mutating := false
	for _, args := range cmds {
		cmd := strings.ToUpper(args[0])
		if redisUnsupported[cmd] {
			return QueryResult{}, fmt.Errorf("%s is not supported in this client (it would block the connection)", cmd)
		}
		if IsRedisMutating(args) {
			mutating = true
			if !allowWrite {
				return QueryResult{}, fmt.Errorf("write command %s is blocked (read-only). Enable writes on the connection to run commands that modify data", cmd)
			}
		}
	}

	start := time.Now()
	cl := s.client(-1)
	defer cl.Close()
	type outcome struct {
		cmd   string
		reply any
	}
	var results []outcome
	for _, args := range cmds {
		if strings.EqualFold(args[0], "SELECT") && len(args) == 2 {
			if n, err := strconv.Atoi(args[1]); err == nil {
				cl.Close()
				cl = s.client(n)
			}
		}
		iargs := make([]any, len(args))
		for i, a := range args {
			iargs[i] = a
		}
		reply, err := cl.Do(ctx, iargs...).Result()
		if err != nil && err != redis.Nil {
			return QueryResult{}, fmt.Errorf("%s: %w", strings.ToUpper(args[0]), err)
		}
		results = append(results, outcome{cmd: strings.Join(args, " "), reply: reply})
	}

	res := QueryResult{Statement: strings.ToUpper(cmds[0][0]), Mutating: mutating}
	if len(results) == 1 {
		res.Columns, res.Rows = redisReplyRows(results[0].reply, maxRows)
	} else {
		res.Columns = []string{"#", "command", "reply"}
		for i, r := range results {
			if len(res.Rows) >= maxRows {
				break
			}
			res.Rows = append(res.Rows, map[string]any{"#": i + 1, "command": r.cmd, "reply": redisReplyJSON(r.reply)})
		}
	}
	res.RowCount = len(res.Rows)
	res.DurationMS = time.Since(start).Milliseconds()
	return res, nil
}

// redisReplyRows renders a RESP reply as a grid. Scalars become one row; arrays one row
// per element; maps (RESP3 HGETALL, CONFIG GET) one row per field.
func redisReplyRows(reply any, maxRows int) ([]string, []map[string]any) {
	switch v := reply.(type) {
	case nil:
		return []string{"value"}, []map[string]any{{"value": nil}}
	case []any:
		// SCAN-style [cursor, [items]]
		if len(v) == 2 {
			if items, ok := v[1].([]any); ok {
				if _, isScalar := v[0].(string); isScalar || isInt(v[0]) {
					cols, rows := redisReplyRows(items, maxRows)
					for _, r := range rows {
						r["cursor"] = fmt.Sprint(v[0])
					}
					return append([]string{"cursor"}, cols...), rows
				}
			}
		}
		rows := make([]map[string]any, 0, len(v))
		pairs := true
		for _, el := range v {
			if p, ok := el.([]any); !ok || len(p) != 2 {
				pairs = false
				break
			}
		}
		if pairs && len(v) > 0 {
			for i, el := range v {
				if i >= maxRows {
					break
				}
				p := el.([]any)
				rows = append(rows, map[string]any{"#": i + 1, "member": redisReplyJSON(p[0]), "score": redisReplyJSON(p[1])})
			}
			return []string{"#", "member", "score"}, rows
		}
		for i, el := range v {
			if i >= maxRows {
				break
			}
			rows = append(rows, map[string]any{"#": i + 1, "value": redisReplyJSON(el)})
		}
		return []string{"#", "value"}, rows
	case map[any]any:
		keys := make([]string, 0, len(v))
		byKey := map[string]any{}
		for k, val := range v {
			ks := fmt.Sprint(k)
			keys = append(keys, ks)
			byKey[ks] = val
		}
		sort.Strings(keys)
		rows := make([]map[string]any, 0, len(keys))
		for _, k := range keys {
			if len(rows) >= maxRows {
				break
			}
			rows = append(rows, map[string]any{"field": k, "value": redisReplyJSON(byKey[k])})
		}
		return []string{"field", "value"}, rows
	case map[string]any:
		m := make(map[any]any, len(v))
		for k, val := range v {
			m[k] = val
		}
		return redisReplyRows(m, maxRows)
	default:
		return []string{"value"}, []map[string]any{{"value": redisReplyJSON(v)}}
	}
}

func isInt(v any) bool {
	switch v.(type) {
	case int, int64, uint64, float64:
		return true
	}
	return false
}

// redisReplyJSON converts nested RESP values into JSON-friendly Go values.
func redisReplyJSON(v any) any {
	switch t := v.(type) {
	case []any:
		out := make([]any, len(t))
		for i, el := range t {
			out[i] = redisReplyJSON(el)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[fmt.Sprint(k)] = redisReplyJSON(val)
		}
		return out
	case []byte:
		return string(t)
	default:
		return t
	}
}

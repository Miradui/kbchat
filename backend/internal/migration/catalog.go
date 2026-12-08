package migration

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/jackc/pgx/v5"
)

// catalogSQL captures logical application structure, not owners, OIDs, storage
// identifiers or dropped-column gaps. Extension-owned relations are excluded.
const catalogSQL = `WITH relations AS (
 SELECT c.* FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname=current_schema() AND c.relname <> 'schema_migrations'
 AND c.relkind IN ('r','p','f','v','m','S')
 AND NOT EXISTS (SELECT 1 FROM pg_depend d WHERE d.classid='pg_class'::regclass
   AND d.objid=c.oid AND d.objsubid=0 AND d.refclassid='pg_extension'::regclass AND d.deptype='e')
), entries AS (
 SELECT 'table.'||c.relname AS key, jsonb_build_object('kind',c.relkind,'persistence',c.relpersistence,
   'rls',c.relrowsecurity,'forceRls',c.relforcerowsecurity,'replicaIdentity',c.relreplident,
   'options',COALESCE(to_jsonb(c.reloptions),'[]'::jsonb),'partition',c.relispartition) AS value FROM relations c
 UNION ALL
 SELECT 'column.'||c.relname||'.'||a.attname, jsonb_build_object(
   'type',format_type(a.atttypid,a.atttypmod),'notNull',a.attnotnull,
   'default',COALESCE(pg_get_expr(d.adbin,d.adrelid),''),'identity',a.attidentity,'generated',a.attgenerated,
   'collation',CASE WHEN a.attcollation=0 THEN '' ELSE a.attcollation::regcollation::text END)
 FROM relations c JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped
 LEFT JOIN pg_attrdef d ON d.adrelid=c.oid AND d.adnum=a.attnum
 UNION ALL
 SELECT 'constraint.'||c.relname||'.'||k.conname, jsonb_build_object('definition',pg_get_constraintdef(k.oid,false),
   'validated',k.convalidated,'deferrable',k.condeferrable,'deferred',k.condeferred,
   'triggers',COALESCE((SELECT jsonb_agg(jsonb_build_object(
     'table',tc.relname,'function',p.proname,'type',t.tgtype,'enabled',t.tgenabled,
     'deferrable',t.tgdeferrable,'deferred',t.tginitdeferred) ORDER BY tc.relname,p.proname,t.tgtype)
     FROM pg_trigger t JOIN pg_class tc ON tc.oid=t.tgrelid JOIN pg_proc p ON p.oid=t.tgfoid
     WHERE t.tgconstraint=k.oid AND t.tgisinternal),'[]'::jsonb))
 FROM relations c JOIN pg_constraint k ON k.conrelid=c.oid
 UNION ALL
 SELECT 'index.'||c.relname||'.'||ic.relname, jsonb_build_object('definition',pg_get_indexdef(i.indexrelid),
   'valid',i.indisvalid,'ready',i.indisready,'live',i.indislive,'unique',i.indisunique,
   'primary',i.indisprimary,'options',COALESCE(to_jsonb(ic.reloptions),'[]'::jsonb))
 FROM relations c JOIN pg_index i ON i.indrelid=c.oid JOIN pg_class ic ON ic.oid=i.indexrelid
 UNION ALL
 SELECT 'trigger.'||c.relname||'.'||t.tgname, jsonb_build_object('definition',pg_get_triggerdef(t.oid,false),'enabled',t.tgenabled)
 FROM relations c JOIN pg_trigger t ON t.tgrelid=c.oid WHERE NOT t.tgisinternal
 UNION ALL
 SELECT 'policy.'||c.relname||'.'||p.polname, jsonb_build_object('command',p.polcmd,'permissive',p.polpermissive,
   'using',pg_get_expr(p.polqual,p.polrelid),'check',pg_get_expr(p.polwithcheck,p.polrelid),'roles',p.polroles::text)
 FROM relations c JOIN pg_policy p ON p.polrelid=c.oid
)
SELECT key,value::text FROM entries ORDER BY key`

var vectorColumnType = regexp.MustCompile(`^vector\(([0-9]+)\)$`)

func readCatalog(ctx context.Context, conn *pgx.Conn) (map[string]string, error) {
	var schema string
	if err := conn.QueryRow(ctx, "SELECT current_schema()").Scan(&schema); err != nil {
		return nil, err
	}
	rows, err := conn.Query(ctx, catalogSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]string)
	for rows.Next() {
		var key, raw string
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		// PostgreSQL qualifies table names in index definitions, whereas FK
		// references use the search path. Normalize only our target schema.
		var value map[string]any
		if err := json.Unmarshal([]byte(raw), &value); err != nil {
			return nil, fmt.Errorf("decode catalog entry %s: %w", key, err)
		}
		for field, entry := range value {
			if text, ok := entry.(string); ok {
				value[field] = normalizeSchemaQualifiers(text, schema)
			}
		}
		if key == "column.document_chunks.embedding" {
			if typ, ok := value["type"].(string); ok && vectorColumnType.MatchString(typ) {
				// Deployment may intentionally use a different embedding dimension.
				// Adoption must never rerun 002 or change the existing vector type.
				value["type"] = "vector(*)"
			}
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		result[key] = string(encoded)
	}
	return result, rows.Err()
}

// Only identifier tokens may be schema qualifiers. Literal contents (including
// quoted defaults containing "public.") and longer identifiers are untouched.
// Input is PostgreSQL-deparsed SQL; this is normalization, never SQL execution.
func normalizeSchemaQualifiers(sql, schema string) string {
	var out strings.Builder
	for i := 0; i < len(sql); {
		start := i
		switch {
		case sql[i] == '\'':
			i++
			for i < len(sql) {
				if sql[i] == '\\' && i+1 < len(sql) {
					i += 2
					continue
				}
				if sql[i] == '\'' {
					i++
					if i < len(sql) && sql[i] == '\'' {
						i++
						continue
					}
					break
				}
				i++
			}
		case sql[i] == '$':
			end := i + 1
			for end < len(sql) && (sqlIdentifierByte(sql[end]) && sql[end] != '$') {
				end++
			}
			if end < len(sql) && sql[end] == '$' {
				tag := sql[i : end+1]
				if close := strings.Index(sql[end+1:], tag); close >= 0 {
					i = end + 1 + close + len(tag)
				} else {
					i = len(sql)
				}
			} else {
				i++
			}
		case sql[i] == '"' || sqlIdentifierByte(sql[i]):
			var identifier string
			if sql[i] == '"' {
				i++
				var token strings.Builder
				for i < len(sql) {
					if sql[i] == '"' {
						i++
						if i < len(sql) && sql[i] == '"' {
							token.WriteByte('"')
							i++
							continue
						}
						break
					}
					token.WriteByte(sql[i])
					i++
				}
				identifier = token.String()
			} else {
				for i < len(sql) && sqlIdentifierByte(sql[i]) {
					i++
				}
				identifier = strings.ToLower(sql[start:i])
			}
			if identifier == schema && i < len(sql) && sql[i] == '.' {
				i++
				continue
			}
		default:
			i++
		}
		out.WriteString(sql[start:i])
	}
	return out.String()
}

func sqlIdentifierByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '$' || b >= 128
}

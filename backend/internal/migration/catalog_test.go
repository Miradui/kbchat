package migration

import "testing"

func TestNormalizeSchemaQualifiersPreservesLiteralsAndIdentifiers(t *testing.T) {
	for _, tc := range []struct{ sql, schema, want string }{
		{`CREATE INDEX x ON public.documents USING btree (id)`, "public", `CREATE INDEX x ON documents USING btree (id)`},
		{`'public.private'::character varying`, "public", `'public.private'::character varying`},
		{`'it''s public.private'::text`, "public", `'it''s public.private'::text`},
		{`E'it\'s public.private'::text`, "public", `E'it\'s public.private'::text`},
		{`$tag$public.private$tag$ || public.x`, "public", `$tag$public.private$tag$ || x`},
		{`otherpublic.x || "public.private" || public.x`, "public", `otherpublic.x || "public.private" || x`},
		{`"my.schema".documents`, "my.schema", `documents`},
		{`"my""schema".documents`, "my\"schema", `documents`},
	} {
		if got := normalizeSchemaQualifiers(tc.sql, tc.schema); got != tc.want {
			t.Errorf("normalize %s: got %s want %s", tc.sql, got, tc.want)
		}
	}
}

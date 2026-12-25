package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func readBrief(t *testing.T, root string, args ...string) brief {
	t.Helper()
	var out bytes.Buffer
	if err := Run(context.Background(), append([]string{"-root", root, "-context"}, args...), &out); err != nil {
		t.Fatal(err)
	}
	var b brief
	if err := json.Unmarshal(out.Bytes(), &b); err != nil {
		t.Fatal(err)
	}
	if len(b.Warnings) > 0 {
		t.Fatalf("unexpected context warnings: %v", b.Warnings)
	}
	return b
}

func TestAgentEvidence(t *testing.T) {
	root := project(t)
	put(t, root, "parse.ts", `import {ApiError} from './errors';
export function delay(s: string) { return Math.ceil(Number(s)); }
export function decode(s: string) {
  throw new ApiError(429, delay(s) || 60);
}`)
	put(t, root, "errors.ts", `export class ApiError {
  retry: number;
  constructor(status: number, seconds: number) {
    this.retry = seconds;
  }
}`)
	put(t, root, "deadline.ts", `import {ApiError} from './errors';
export function deadline(e: ApiError) { return e.retry * 1000; }`)
	put(t, root, "unrelated.ts", `const object = {retry:1}; export const limit = object.retry;`)
	for _, p := range []string{"a.ts", "b.ts", "c.ts", "z.test.ts"} {
		put(t, root, p, "import {delay} from './parse';\nexport const x = delay('2.5');")
	}
	b := readBrief(t, root, "-from", "parse.ts#delay", "-limit", "2")
	if b.Mode != "plan" || b.Verification != "not_run" || len(b.Items) != 2 || b.Omitted != 2 || b.Items[1].Path != "z.test.ts" || b.Items[1].Role != "test" || b.Items[1].From.Symbol != "delay" || !strings.Contains(b.Items[1].Code, "delay('2.5')") {
		t.Fatalf("unexpected reading list: %+v", b)
	}
	if len(b.Sources) != 1 || !strings.Contains(b.Sources[0].Signature, "s: string") || !slices.Contains(b.Sources[0].Calls, "Math.ceil") {
		t.Fatalf("missing contract: %+v", b.Sources)
	}
	if len(b.Local) != 1 || b.Local[0].Argument == nil || b.Local[0].Argument.Position != 2 || b.Local[0].Argument.Callee != "ApiError" {
		t.Fatalf("missing local argument: %+v", b.Local)
	}
	field := b.Local[0].Field
	if field == nil || field.Path != "errors.ts" || field.Line != 4 || field.Name != "retry" || len(field.References) != 1 || field.References[0].Path != "deadline.ts" || field.References[0].Line != 2 {
		t.Fatalf("field identity lost: %+v", field)
	}
}

func TestAgentHTTP(t *testing.T) {
	plan, err := loadLayout("testdata/flow", "ts", "")
	if err != nil {
		t.Fatal(err)
	}
	s := newSession(context.Background(), plan, "HEAD")
	defer s.close()
	h := s.handler(nil, 3)
	get := func(query string, status int) brief {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:7331/api/context?"+query, nil))
		if w.Code != status {
			t.Fatalf("%d: %s", w.Code, w.Body.String())
		}
		var b brief
		if status == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil {
				t.Fatal(err)
			}
		}
		return b
	}
	b := get("from=price.ts%23price&focus=INVOICE&limit=1&expand=true&depth=2", 200)
	if !b.Boundary || b.Omitted != 2 || len(b.Items) != 1 || b.Items[0].Path != "invoice.ts" || len(b.Items[0].Chain) != 3 || b.Items[0].Chain[0].Symbol != "price" {
		t.Fatalf("missing focused chain: %+v", b)
	}
	b = get("from=tax.ts%23tax&from=rebate.ts%23rebate&depth=all", 200)
	if len(b.Items) != 1 || b.Items[0].Score != 200 || len(b.Items[0].Contributors) != 2 || b.Boundary {
		t.Fatalf("lost independent sources: %+v", b)
	}
	b = get("from=price.ts:1&depth=0", 200)
	if len(b.Sources) != 1 || len(b.Items) != 0 || len(b.Local) != 0 {
		t.Fatalf("depth zero: %+v", b)
	}
	for _, query := range []string{"limit=0", "limit=51", "limit=no", "depth=-1", "expand=abc", "from=../secret.ts"} {
		get(query, 400)
	}
}

func TestAgentNuxtResult(t *testing.T) {
	root := project(t)
	put(t, root, "app/composables/useCart.ts", `export const useCart = () => ({ setQuantity() {} });`)
	put(t, root, "app/pages/cart.vue", `<script setup lang="ts">
const cart = useCart()
function other(cart: any) { cart.unrelated() }
function add() { cart.setQuantity(5) }
</script>`)
	b := readBrief(t, root, "-adapter", "nuxt", "-from", "app/composables/useCart.ts#useCart")
	if len(b.Items) != 1 || len(b.Items[0].Uses) != 1 || b.Items[0].Uses[0].Line != 4 || b.Items[0].Uses[0].Text != "cart.setQuantity(5)" {
		t.Fatalf("wrong local flow: %+v", b)
	}
}

func TestAgentPHPCall(t *testing.T) {
	root := phpProject(t, `return Text::from('hello')->resolve('en');`)
	b := readBrief(t, root, "-adapter", "php", "-from", "app/Values/Label.php#Label.resolve", "-limit", "1")
	if len(b.Items) != 1 || b.Items[0].Operation != "call" || !strings.Contains(b.Items[0].Code, "->resolve") || !strings.Contains(b.Sources[0].Signature, "resolve($locale)") {
		t.Fatalf("missing PHP evidence: %+v", b)
	}
}

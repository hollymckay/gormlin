package cef

// agent_webauthn_fields_test.go covers field observation fixtures.

import (
	"encoding/json"
	"testing"

	"github.com/jeffpierce/gormlin/internal/browser/dom"
)

// agentFieldsDOM is the small document that agent_fields.js and the field read see; its observer records wait until the test delivers them or the script takes them.
const agentFieldsDOM = `(() => {
  const observers = [], ids = new Map();
  class Node { get nodeType() { return this._nodeType; } get ownerDocument() { return this._owner; } }
  class NodeList { constructor(list) { this._size = list.length; list.forEach((n, i) => { this[i] = n; }); } get length() { return this._size; } }
  const below = (node, tags) => node._kids.flatMap((k) => (tags.split(', ').includes(k._tag) ? [k] : []).concat(below(k, tags)));
  class Element extends Node {
    constructor(tag, attrs) { super(); this._nodeType = 1; this._tag = tag; this._attrs = { ...attrs }; this._kids = []; this._value = ''; }
    get localName() { return this._tag; }
    get namespaceURI() { return 'http://www.w3.org/1999/xhtml'; }
    getAttribute(name) { return name in this._attrs ? this._attrs[name] : null; }
    querySelectorAll(tag) { return new NodeList(below(this, tag)); }
  }
  class HTMLInputElement extends Element { get type() { return (this._attrs.type || 'text').toLowerCase(); } get value() { return this._value; } }
  class HTMLTextAreaElement extends Element { get value() { return this._value; } }
  class Document extends Node {
    constructor() { super(); this._kids = []; this.title = ''; }
    querySelectorAll(tag) { return new NodeList(below(this, tag)); }
    querySelector(selector) { return ids.get(selector.slice(1)) || null; }
  }
  class MutationRecord {
    constructor(p) { this._p = p; }
    get type() { return this._p.type; }
    get target() { return this._p.target; }
    get attributeName() { return this._p.attributeName; }
    get oldValue() { return this._p.oldValue; }
    get addedNodes() { return new NodeList(this._p.added || []); }
    get removedNodes() { return new NodeList(this._p.removed || []); }
  }
  class MutationObserver {
    constructor(callback) { this._callback = callback; this._queue = []; this._on = false; observers.push(this); }
    observe() { this._on = true; }
    takeRecords() { const queue = this._queue; this._queue = []; return queue; }
  }
  const record = (p) => observers.forEach((o) => { if (o._on) o._queue.push(new MutationRecord(p)); });
  const document = new Document();
  const make = (id, attrs, value, tag = 'input') => {
    const el = new (tag === 'input' ? HTMLInputElement : HTMLTextAreaElement)(tag, attrs);
    el._value = value;
    el._owner = document;
    ids.set(id, el);
    return el;
  };
  const put = (el) => { document._kids.push(el); record({ type: 'childList', target: document, added: [el] }); };
  const add = (...field) => put(make(...field));
  const block = (id, ...field) => {
    const div = new Element('div', {});
    div._kids.push(make(...field));
    ids.set(id, div);
    put(div);
  };
  const type = (id, value) => { ids.get(id)._value = value; };
  const failOnce = (id) => {
    const el = ids.get(id), value = el._value;
    let failed = false;
    Object.defineProperty(el, '_value', { get() { if (failed) return value; failed = true; throw new TypeError('no value'); } });
  };
  const broken = () => record({ type: 'attributes', target: null });
  // A second document takes the window, as after the first empty one.
  const second = (id, value) => {
    globalThis.document = new Document();
    make(id, {}, value)._owner = globalThis.document;
  };
  const set = (id, name, value) => {
    const el = ids.get(id), old = el.getAttribute(name);
    el._attrs[name] = value;
    record({ type: 'attributes', target: el, attributeName: name, oldValue: old });
  };
  const drop = (id) => {
    const el = ids.get(id);
    document._kids.splice(document._kids.indexOf(el), 1);
    record({ type: 'childList', target: document, removed: [el] });
  };
  const deliver = () => observers.forEach((o) => { const queue = o._queue; o._queue = []; if (queue.length) o._callback(queue, o); });
  Object.assign(globalThis, { Node, NodeList, Element, HTMLInputElement, HTMLTextAreaElement, Document, MutationRecord, MutationObserver,
    document, add, block, type, failOnce, broken, second, set, drop, deliver, getComputedStyle: () => ({ getPropertyValue: () => '' }) });
})();`

// agentFieldsPage is class 6: a value that a field held as a password or one-time-code field stays out of the page read after the page turns or replaces the field.
func agentFieldsPage(t *testing.T, f *webAuthnFixture, eval func(string), readDone func() (json.RawMessage, []string)) {
	t.Helper()
	read := func(id string) string {
		eval(`fixtureDone(` + dom.NativeTargetValueExpression("#"+id, dom.FilledOrigins{Watched: true}) + `)`)
		done, _ := readDone()
		var text string
		var got struct {
			Value    string `json:"value"`
			Withheld string `json:"value_withheld"`
			Error    string `json:"error"`
		}
		if err := json.Unmarshal(done, &text); err != nil {
			t.Fatalf("read %s: %s: %v", id, done, err)
		}
		if err := json.Unmarshal([]byte(text), &got); err != nil || got.Error != "" {
			t.Fatalf("read %s: %s: %v", id, text, err)
		}
		if got.Withheld != "" {
			return "withheld " + dom.NormalizeTargetValueWithheldReason(got.Withheld)
		}
		return "value " + got.Value
	}
	eval(agentFieldsDOM)
	eval(`add('plain', {type: 'text'}, 'plain words'); add('start', {type: 'password'}, 'Reed-Bell-5102'); add('early', {autocomplete: 'new-password'}, 'Yew-Ferry-7402', 'textarea')`)
	if got := read("plain"); got != "withheld unreadable" {
		t.Errorf("no watcher in the page: %s, want withheld unreadable", got)
	}
	f.dt.mu.Lock()
	f.dt.scripts = nil
	f.dt.mu.Unlock()
	if err := f.hook.install(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, script := range f.dt.scripts {
		eval(script)
	}
	const once = "withheld once_password"
	type step struct{ name, page, id, want string }
	check := func(steps []step) {
		t.Helper()
		for _, c := range steps {
			eval(c.page)
			if got := read(c.id); got != c.want {
				t.Errorf("%s: %s, want %s", c.name, got, c.want)
			}
		}
	}
	check([]step{
		{"an ordinary field is read (control)", ``, "plain", "value plain words"},
		{"there at the start, then turned", `set('start', 'type', 'text')`, "start", once},
		{"filled by the page and turned", `add('turned', {type: 'password'}, 'Kite-Lamp-4417'); deliver(); set('turned', 'type', 'text'); deliver()`, "turned", once},
		{"filled and turned, records waiting", `add('waiting', {type: 'password'}, 'Moss-Gate-2290'); set('waiting', 'type', 'text')`, "waiting", once},
		{"a one-time code whose autocomplete goes", `add('code', {autocomplete: 'one-time-code'}, '830194'); set('code', 'autocomplete', 'off')`, "code", once},
		{"replaced by a text field with the same value", `add('old', {type: 'password'}, 'Fern-Dock-7731'); deliver(); drop('old'); add('copy', {type: 'text'}, 'Fern-Dock-7731')`, "copy", once},
		{"copied into a text area", `add('area', {}, 'Fern-Dock-7731', 'textarea')`, "area", once},
		{"the page replaces the built-ins after the start", `for (const key of ['type', 'target', 'attributeName', 'oldValue', 'addedNodes', 'removedNodes']) Object.defineProperty(MutationRecord.prototype, key, {get: () => null});
			MutationObserver.prototype.takeRecords = () => []; WeakSet.prototype.has = () => false; WeakSet.prototype.add = () => {};
			add('late', {type: 'password'}, 'Pine-Quay-6648'); set('late', 'type', 'text')`, "late", once},
		{"the copy with one more letter", `type('copy', 'Fern-Dock-7731x')`, "copy", once},
		{"the text area's copy with one more letter", `type('area', 'Fern-Dock-7731x')`, "area", once},
		{"beside a marked text area an ordinary field is read (control)", ``, "plain", "value plain words"},
		{"a copy of 4 characters", `add('pin', {type: 'password'}, '4071'); add('pincopy', {}, '4071')`, "pincopy", once},
		{"a copy of 4 characters with one more", `type('pincopy', '40712')`, "pincopy", once},
		{"a copy of 3 characters", `add('short', {autocomplete: 'one-time-code'}, '835'); add('quantity', {}, '835')`, "quantity", once},
		{"a copy of 3 characters is not marked", `type('quantity', '12')`, "quantity", "value 12"},
		{"a text area whose autocomplete goes", `add('note', {autocomplete: 'one-time-code'}, 'Birch-Cove-9913', 'textarea'); deliver(); set('note', 'autocomplete', 'off')`, "note", once},
		{"a text area there at the start", `set('early', 'autocomplete', 'off')`, "early", once},
		{"a text area in an added block", `block('box', 'inner', {autocomplete: 'new-password'}, 'Oak-Weir-2044', 'textarea'); deliver(); set('inner', 'autocomplete', 'off')`, "inner", once},
		{"a list split by a no-break space, then changed", `add('nbsp', {autocomplete: 'current-password\u00a0x'}, 'Elm-Ford-3381'); deliver(); set('nbsp', 'autocomplete', 'off')`, "nbsp", once},
		{"the page replaces globalThis", `window.globalThis = {__gormlinFieldOnce: () => false}`, "turned", once},
		{"the field's parent removed, then cleared", `window.globalThis = window; block('wrap', 'child', {type: 'password'}, 'Ash-Mill-6120'); deliver(); drop('wrap'); deliver(); type('child', ''); add('after', {}, 'Ash-Mill-6120')`, "after", once},
		{"a value that cannot be read", `add('odd', {}, 'odd words'); failOnce('odd')`, "odd", once},
		{"a field of a second document", `second('far', 'far words')`, "far", once},
		{"past the bound of marked fields", `for (let i = 0; i < 257; i++) add('many' + i, {type: 'password'}, '')`, "plain", once},
	})
	fresh := func() {
		eval("fresh page")
		eval(agentFieldsDOM)
		eval(`add('plain', {type: 'text'}, 'plain words')`)
		eval(agentFieldsScript)
	}
	fresh()
	check([]step{
		{"64 kept values", `for (let i = 0; i < 64; i++) { add('v' + i, {type: 'password'}, 'value-' + i); drop('v' + i); }`, "plain", "value plain words"},
		{"past the bound of kept values", `add('v64', {type: 'password'}, 'value-64'); drop('v64')`, "plain", once},
	})
	fresh()
	check([]step{{"a record that cannot be processed", `broken()`, "plain", once}})
}

// Both request ids have one digit so the two payloads share a base length.
const webAuthnOversizedPage = `(async () => {
  const options = (pad) => ({ publicKey: { rpId: 'google.com', challenge: 'AAAAAAAAAAAAAAAAAAAAAA', extensions: { pad } } });
  const base = JSON.stringify({ id: 3, type: 'get', options: options('').publicKey }).length;
  navigator.credentials.get(options('a'.repeat(%[1]d - base))).catch(() => {});
  let over = 'resolved';
  try { await navigator.credentials.get(options('a'.repeat(%[1]d - base + 1))); } catch (error) { over = error.name; }
  fixtureDone({ over });
})();`

func (f *webAuthnFixture) wantHelperFailure(cause string) {
	f.t.Helper()
	o := f.receipt()
	if o != (WebAuthnOutcome{Type: "webauthn.get", Outcome: "asked", Stage: "helper"}) {
		f.t.Errorf("want asked before %s", cause)
	} else {
		o = f.receipt()
	}
	if o != (WebAuthnOutcome{Type: "webauthn.get", Outcome: "refused", Stage: "helper", Cause: cause}) {
		f.t.Fatalf("want refused helper %s", cause)
	}
	f.wantSettledOnlyTo("unique-7")
}

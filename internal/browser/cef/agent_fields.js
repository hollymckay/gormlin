// agent_fields.js -- marks each input or text area that was a password or one-time-code field, so the page read (dom/native_fields.go) still withholds its value after the page turns or replaces it.
// Every built-in is taken here, before the page's scripts, because the page can replace them afterwards.
(() => {
  'use strict';
  const g = globalThis;
  const fieldOnce = '__gormlinFieldOnce';
  if (Object.prototype.hasOwnProperty.call(g, fieldOnce)) return;
  const apply = Reflect.apply;
  const getter = (proto, key) => {
    const get = Object.getOwnPropertyDescriptor(proto, key).get;
    return (target) => apply(get, target, []);
  };
  const method = (proto, key) => {
    const run = proto[key];
    return (target, ...args) => apply(run, target, args);
  };
  const nodeType = getter(Node.prototype, 'nodeType');
  const ownerDocument = getter(Node.prototype, 'ownerDocument');
  const observed = document;
  const localName = getter(Element.prototype, 'localName');
  const namespace = getter(Element.prototype, 'namespaceURI');
  const attribute = method(Element.prototype, 'getAttribute');
  const below = method(Element.prototype, 'querySelectorAll');
  const inDocument = method(Document.prototype, 'querySelectorAll');
  const size = getter(NodeList.prototype, 'length');
  const inputType = getter(HTMLInputElement.prototype, 'type');
  const inputValue = getter(HTMLInputElement.prototype, 'value');
  const areaValue = getter(HTMLTextAreaElement.prototype, 'value');
  const [recordType, recordTarget, recordAttribute, recordOld, recordAdded, recordRemoved] =
    ['type', 'target', 'attributeName', 'oldValue', 'addedNodes', 'removedNodes'].map((key) => getter(MutationRecord.prototype, key));
  const take = method(MutationObserver.prototype, 'takeRecords');
  const lower = method(String.prototype, 'toLowerCase');
  const trim = method(String.prototype, 'trim');
  const has = method(WeakSet.prototype, 'has');
  const add = method(WeakSet.prototype, 'add');
  const xhtml = 'http://www.w3.org/1999/xhtml';

  // Past either bound every text field of the document is withheld. No array is used: a page's setter on Array.prototype would see the entry.
  const maxFields = 256, maxValues = 64;
  const marked = new WeakSet();
  const fields = Object.create(null), kept = Object.create(null);
  let fieldCount = 0, valueCount = 0, over = false;

  const isField = (node) => nodeType(node) === 1 && (localName(node) === 'input' || localName(node) === 'textarea') && namespace(node) === xhtml;
  const valueOf = (el) => localName(el) === 'input' ? inputValue(el) : areaValue(el);
  // secretTokens splits without a RegExp, whose methods the page can replace.
  const secretTokens = (text) => {
    const list = lower(text || '');
    let token = '';
    for (let i = 0; i <= list.length; i++) {
      const c = i < list.length ? list[i] : ' ';
      if (trim(c) !== '') { // trim strips exactly what the read's /\s+/ splits at
        token += c;
        continue;
      }
      if (token === 'current-password' || token === 'new-password' || token === 'one-time-code') return true;
      token = '';
    }
    return false;
  };
  const secretNow = (el) => (localName(el) === 'input' && inputType(el) === 'password') || secretTokens(attribute(el, 'autocomplete'));
  const mark = (el) => {
    if (has(marked, el)) return;
    if (fieldCount === maxFields) return void (over = true);
    add(marked, el);
    fields[fieldCount++] = el;
  };
  const keep = (el) => {
    const value = valueOf(el);
    if (value === '' || value in kept) return;
    if (valueCount === maxValues) return void (over = true);
    kept[value] = true;
    valueCount++;
  };
  const visit = (el, removed) => {
    if (!isField(el)) return;
    if (secretNow(el)) mark(el);
    if (removed && has(marked, el)) keep(el);
  };
  const scan = (node, removed) => {
    if (nodeType(node) !== 1) return;
    visit(node, removed);
    const list = below(node, 'input, textarea');
    for (let i = 0; i < size(list); i++) visit(list[i], removed);
  };
  // A lost record could be a turned field, so any failure here withholds the whole document.
  const process = (records) => {
    try {
      for (let i = 0; i < records.length; i++) {
        const record = records[i];
        if (recordType(record) === 'attributes') {
          const el = recordTarget(record);
          if (!isField(el)) continue;
          const old = recordOld(record);
          const wasSecret = recordAttribute(record) === 'type' ? localName(el) === 'input' && lower(old || '') === 'password' : secretTokens(old);
          if (wasSecret || secretNow(el)) mark(el);
          if (has(marked, el)) keep(el);
          continue;
        }
        const added = recordAdded(record);
        for (let j = 0; j < size(added); j++) scan(added[j], false);
        const removed = recordRemoved(record);
        for (let j = 0; j < size(removed); j++) scan(removed[j], true);
      }
    } catch (_) {
      over = true;
    }
  };

  const observer = new MutationObserver(process);
  observer.observe(document, { subtree: true, childList: true, attributeFilter: ['type', 'autocomplete'], attributeOldValue: true });
  const present = inDocument(document, 'input, textarea');
  for (let i = 0; i < size(present); i++) visit(present[i], false);

  // Neither writable nor configurable; it answers yes or no, never with a value.
  Object.defineProperty(g, fieldOnce, {
    value: (el) => {
      try {
        process(take(observer));
        if (over || has(marked, el) || ownerDocument(el) !== observed) return true;
        const value = isField(el) ? valueOf(el) : '';
        if (value === '') return false;
        let same = value in kept;
        for (let i = 0; !same && i < fieldCount; i++) same = valueOf(fields[i]) === value;
        // A copy stays marked after it changes; under 4 characters one digit would mark an unrelated box for good.
        if (same && value.length >= 4) mark(el);
        return same;
      } catch (_) {
        return true;
      }
    },
  });
})();

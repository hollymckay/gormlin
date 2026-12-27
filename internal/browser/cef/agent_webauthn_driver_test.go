package cef

// agent_webauthn_driver_test.go covers page script fixtures.

// webAuthnNodeDriver is a page realm in node:vm with WebAuthn's interfaces as
// a browser exposes them (constructors illegal), the binding writing to
// stdout, and every stdin line {"eval": source} evaluated in the page.
const webAuthnNodeDriver = `
const vm = require('node:vm');
const readline = require('node:readline');
const out = (o) => process.stdout.write(JSON.stringify(o) + '\n');
const page = { btoa, atob, TextEncoder, TextDecoder, DOMException, AbortController, crypto, location: { origin: process.argv[1] } };
vm.createContext(page);
vm.runInContext(` + "`" + `
  globalThis.window = globalThis;
  const illegal = () => { throw new TypeError('Illegal constructor'); };
  globalThis.AuthenticatorResponse = class AuthenticatorResponse { constructor() { illegal(); } };
  globalThis.AuthenticatorAttestationResponse = class AuthenticatorAttestationResponse extends AuthenticatorResponse {};
  globalThis.AuthenticatorAssertionResponse = class AuthenticatorAssertionResponse extends AuthenticatorResponse {};
  globalThis.PublicKeyCredential = class PublicKeyCredential {
    constructor() { illegal(); }
    static async isConditionalMediationAvailable() { return true; }
    static async isUserVerifyingPlatformAuthenticatorAvailable() { return true; }
    static async getClientCapabilities() { return { conditionalGet: true }; }
  };
  globalThis.probe = () => Promise.all([PublicKeyCredential.isConditionalMediationAvailable(),
    PublicKeyCredential.isUserVerifyingPlatformAuthenticatorAvailable(), PublicKeyCredential.getClientCapabilities()]);
  class CredentialsContainer {
    create() { return Promise.reject(new DOMException('native create', 'NotSupportedError')); }
    get() { return Promise.reject(new DOMException('native get', 'NotSupportedError')); }
  }
  globalThis.navigator = { credentials: Object.create(CredentialsContainer.prototype) };
` + "`" + `, page);
page.__gormlinWebAuthnRequest = (payload) => out({ binding: payload });
page.fixtureDone = (report) => out({ done: report });
// The source 'fresh page' swaps in an empty window, because a watcher that is past a bound stays past it.
let current = page;
const blank = () => {
  const next = { fixtureDone: page.fixtureDone, location: page.location };
  vm.createContext(next);
  vm.runInContext('globalThis.window = globalThis', next);
  return next;
};
readline.createInterface({ input: process.stdin }).on('line', (line) => {
  try {
    const source = JSON.parse(line).eval;
    if (source === 'fresh page') current = blank(); else vm.runInContext(source, current);
  } catch (error) { out({ error: String(error) }); }
});
`

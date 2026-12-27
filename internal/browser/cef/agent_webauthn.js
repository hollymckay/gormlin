// agent_webauthn.js -- gormlin's WebAuthn document shim (agent_webauthn.go):
// runs before the page's scripts, hands each publicKey create or get to the
// __gormlinWebAuthnRequest binding, and settles it only from the hook's own
// __gormlinWebAuthnSettle call; any other credential request stays native.
(() => {
  'use strict';
  const g = globalThis;
  const settleName = '__gormlinWebAuthnSettle';
  const bindingName = '__gormlinWebAuthnRequest';
  if (Object.prototype.hasOwnProperty.call(g, settleName)) return;
  const bind = g[bindingName];
  const nav = g.navigator;
  const container = nav && nav.credentials;
  const PKC = g.PublicKeyCredential;
  const Attestation = g.AuthenticatorAttestationResponse;
  const Assertion = g.AuthenticatorAssertionResponse;
  // The hook provides neither autofill nor a guaranteed platform authenticator, even when native probes say otherwise.
  if (typeof PKC === 'function') {
    PKC.isConditionalMediationAvailable = async () => false;
    PKC.isUserVerifyingPlatformAuthenticatorAvailable = async () => false;
    PKC.getClientCapabilities = async () => ({});
  }
  if (typeof bind !== 'function') return;
  const receipt = (cause) => {
    try { bind(cause); } catch (_) { /* A detached binding cannot report its own loss. */ }
  };
  if (!container || typeof PKC !== 'function' ||
      typeof Attestation !== 'function' || typeof Assertion !== 'function') return receipt('interfaces_missing');
  try { delete g[bindingName]; } catch (_) { /* a non-configurable binding stays; the hook trusts no payload anyway */ }

  const origin = g.location.origin;
  const DOMEx = g.DOMException;
  const stringify = JSON.stringify;
  const parse = JSON.parse;
  const btoa = g.btoa.bind(g);
  const atob = g.atob.bind(g);
  const isView = ArrayBuffer.isView;
  const AB = ArrayBuffer;
  const U8 = Uint8Array;
  const isArray = Array.isArray;
  const containerProto = Object.getPrototypeOf(container);
  const nativeCreate = containerProto.create;
  const nativeGet = containerProto.get;
  const pending = new Map();
  let next = 0;
  // payloadMax is agent_webauthn.go's webAuthnPayloadMax: the hook drops a larger request unread, so the shim refuses it itself.
  const payloadMax = 65536;
  // overMax reports whether text's UTF-8 length exceeds payloadMax; JSON.stringify output has no lone surrogate.
  const overMax = (text) => {
    let n = 0;
    for (let i = 0; i < text.length && n <= payloadMax; i++) {
      const c = text.charCodeAt(i);
      if (c < 0x80) n += 1;
      else if (c < 0x800) n += 2;
      else if (c >= 0xd800 && c < 0xdc00) { n += 4; i++; }
      else n += 3;
    }
    return n > payloadMax;
  };

  const notAllowed = () => new DOMEx('The operation either timed out or was not allowed.', 'NotAllowedError');
  const aborted = (signal) => (signal.reason !== undefined ? signal.reason : new DOMEx('The operation was aborted.', 'AbortError'));

  const toB64 = (source) => {
    const bytes = source instanceof AB ? new U8(source) : new U8(source.buffer, source.byteOffset, source.byteLength);
    let binary = '';
    for (let i = 0; i < bytes.length; i += 0x8000) {
      binary += String.fromCharCode.apply(null, bytes.subarray(i, i + 0x8000));
    }
    return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
  };
  const fromB64 = (text) => {
    const binary = atob(text.replace(/-/g, '+').replace(/_/g, '/'));
    const bytes = new U8(binary.length);
    for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
    return bytes.buffer;
  };
  // jsonify is WebAuthn's JSON form of the options: every BufferSource becomes base64url; depth is bounded.
  const jsonify = (value, depth) => {
    if (depth > 16) throw new TypeError('options nest too deeply');
    if (value instanceof AB || isView(value)) return toB64(value);
    if (isArray(value)) return value.map((v) => jsonify(v, depth + 1));
    if (value !== null && typeof value === 'object') {
      const out = {};
      for (const key of Object.keys(value)) {
        const v = value[key];
        if (v !== undefined && typeof v !== 'function') out[key] = jsonify(v, depth + 1);
      }
      return out;
    }
    return value;
  };
  const define = (target, props) => {
    for (const key of Object.keys(props)) Object.defineProperty(target, key, { value: props[key], enumerable: true });
    return target;
  };
  const credential = (type, record) => {
    const r = record.response;
    const clientDataJSON = fromB64(r.clientDataJSON);
    const authenticatorData = fromB64(r.authenticatorData);
    let response;
    if (type === 'create') {
      const transports = r.transports.slice();
      const publicKey = r.publicKey ? fromB64(r.publicKey) : null;
      response = define(Object.create(Attestation.prototype), {
        clientDataJSON,
        attestationObject: fromB64(r.attestationObject),
        getTransports: () => transports.slice(),
        getAuthenticatorData: () => authenticatorData.slice(0),
        getPublicKey: () => (publicKey ? publicKey.slice(0) : null),
        getPublicKeyAlgorithm: () => r.publicKeyAlgorithm,
      });
    } else {
      response = define(Object.create(Assertion.prototype), {
        clientDataJSON,
        authenticatorData,
        signature: fromB64(r.signature),
        userHandle: r.userHandle ? fromB64(r.userHandle) : null,
      });
    }
    const json = stringify(record);
    return define(Object.create(PKC.prototype), {
      id: record.id,
      rawId: fromB64(record.rawId),
      type: 'public-key',
      authenticatorAttachment: record.authenticatorAttachment || null,
      response,
      getClientExtensionResults: () => ({}),
      toJSON: () => parse(json),
    });
  };

  Object.defineProperty(g, settleName, {
    value: (record) => {
      const request = pending.get(record.id);
      if (!request) return false;
      pending.delete(record.id);
      if (!record.ok) {
        request.reject(notAllowed());
        return;
      }
      try {
        request.resolve(credential(request.type, record.credential));
        return true;
      } catch (_) {
        request.reject(notAllowed());
        return false;
      }
    },
  });

  const request = (type, options, native, self) => {
    if (options === null || typeof options !== 'object' || !('publicKey' in options)) return native.call(self, options);
    receipt('entered:' + type + ':' + origin);
    const signal = options.signal;
    if (signal && signal.aborted) {
      receipt('already_aborted');
      return Promise.reject(aborted(signal));
    }
    if (type === 'get' && options.mediation === 'conditional') {
      // No autofill UI exists here: a conditional request waits for its abort and never starts a ceremony.
      receipt('conditional_parked');
      return new Promise((_, reject) => {
        if (signal) signal.addEventListener('abort', () => reject(aborted(signal)), { once: true });
      });
    }
    let publicKey;
    try {
      publicKey = jsonify(options.publicKey, 0);
    } catch (_) {
      receipt('options_unreadable');
      return Promise.reject(new TypeError('The publicKey options cannot be read.'));
    }
    const id = ++next;
    let payload;
    try {
      payload = stringify({ id, type, options: publicKey });
    } catch (_) {
      receipt('options_unreadable');
      return Promise.reject(notAllowed());
    }
    if (signal && signal.aborted) {
      receipt('already_aborted');
      return Promise.reject(aborted(signal));
    }
    if (overMax(payload)) {
      receipt('payload_oversized');
      return Promise.reject(notAllowed());
    }
    return new Promise((resolve, reject) => {
      // A page listener can retry before our listener runs on the same signal.
      for (const prior of pending.values()) {
        if (prior.signal && prior.signal.aborted) prior.abort();
      }
      const abort = () => {
        if (!pending.delete(id)) return;
        receipt('abort:' + id);
        reject(aborted(signal));
      };
      pending.set(id, { type, resolve, reject, signal, abort });
      if (signal) signal.addEventListener('abort', abort, { once: true });
      try {
        bind(payload);
      } catch (_) {
        pending.delete(id);
        reject(notAllowed());
      }
    });
  };
  Object.defineProperty(containerProto, 'create', {
    value: function create(options) { return request('create', options, nativeCreate, this); },
    writable: true, configurable: true,
  });
  Object.defineProperty(containerProto, 'get', {
    value: function get(options) { return request('get', options, nativeGet, this); },
    writable: true, configurable: true,
  });
  receipt('installed:' + origin);
})();

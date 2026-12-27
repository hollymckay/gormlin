#!/usr/bin/env node
import { createHash } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import path from 'node:path';
import process from 'node:process';
import { fileURLToPath } from 'node:url';
import { check } from './pin-check.mjs';
import { update } from './pin-update.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));
const pin = JSON.parse(await readFile(path.join(here, 'pin.json'), 'utf8'));

function valueAt(root, dotted) {
  return dotted.split('.').reduce((value, key) => value?.[key], root);
}

function cacheRoot(platform) {
  const template = pin.sdkCacheRoots?.[platform];
  if (!template) throw new Error(`No SDK cache root is configured for ${platform}`);
  if (platform === 'windows-x64') {
    const local = process.env.LOCALAPPDATA;
    if (!local) throw new Error('LOCALAPPDATA is required to resolve the Windows CEF SDK cache');
    return template.replace('%LOCALAPPDATA%', local.replace(/[\\/]+$/, ''));
  }
  const home = process.env.HOME;
  if (!home) throw new Error('HOME is required to resolve the CEF SDK cache');
  return template.replace('$HOME', home.replace(/[\\/]+$/, ''));
}

function sdkCachePath(platform) {
  const item = pin.platforms[platform];
  if (!item) throw new Error(`Unknown CEF platform: ${platform}`);
  return path.join(cacheRoot(platform), item.artifact);
}

async function digest(file, algorithm) {
  return createHash(algorithm).update(await readFile(file)).digest('hex');
}

function fail(message) {
  console.error(message);
  process.exitCode = 1;
}

const [command, ...args] = process.argv.slice(2);
if (command === 'get') {
  const key = args.length === 1 ? args[0] : `platforms.${args[0]}.${args[1]}`;
  const value = valueAt(pin, key);
  if (value === undefined || value === null || typeof value === 'object') {
    fail(`Unknown scalar pin field: ${key}`);
  } else {
    process.stdout.write(`${value}\n`);
  }
} else if (command === 'report') {
  console.log(`CEF ${pin.cefVersion}; Chromium ${pin.chromiumVersion}; CEF API ${pin.apiVersion}`);
  console.log('SDK cache roots (each artifact is a separate immutable directory):');
  for (const [platform, root] of Object.entries(pin.sdkCacheRoots ?? {})) console.log(`  ${platform}: ${root}`);
  for (const [platform, item] of Object.entries(pin.platforms)) {
    console.log(`${platform}: ${item.artifact}`);
    console.log(`  archive: ${item.archive} (${item.archiveBytes} bytes)`);
    console.log(`  SHA-1: ${item.checksums.sha1}`);
    console.log(`  SHA-256: ${item.checksums.sha256}`);
    console.log(`  notices: LICENSE ${item.notices.license.sha256}; CREDITS ${item.notices.credits.sha256}`);
  }
} else if (command === 'check') {
  process.exitCode = await check(pin);
} else if (command === 'update') {
  const flag = args.indexOf('--cache-dir');
  await update(pin, path.join(here, 'pin.json'), args[0], flag >= 0 ? args[flag + 1] : undefined);
} else if (command === 'sdk-cache-path') {
  const [platform] = args;
  try {
    process.stdout.write(`${sdkCachePath(platform)}\n`);
  } catch (error) {
    fail(error.message);
  }
} else if (command === 'cache-salt') {
  const [platform] = args;
  const item = pin.platforms[platform];
  if (!item) {
    fail(`Unknown CEF platform: ${platform}`);
  } else {
    process.stdout.write(`GORMLIN_CEF_PIN_${item.checksums.sha256.toUpperCase()}\n`);
  }
} else if (command === 'verify-sdk') {
  const [platform, sdkRoot] = args;
  const item = pin.platforms[platform];
  if (!item || !sdkRoot) {
    fail('Usage: pin.mjs verify-sdk <windows-x64|macos-arm64|linux-x64|linux-arm64> <sdk-root>');
  } else {
    const root = path.resolve(sdkRoot);
    const marker = (await readFile(path.join(root, '.pin'), 'utf8')).trim();
    if (marker !== item.artifact) fail(`SDK marker mismatch: expected ${item.artifact}; found ${marker}`);
    const archiveMarker = (await readFile(path.join(root, '.archive.sha256'), 'utf8')).trim().toLowerCase();
    if (archiveMarker !== item.checksums.sha256) fail(`SDK archive marker mismatch: expected ${item.checksums.sha256}; found ${archiveMarker}`);
    const versions = await readFile(path.join(root, 'include', 'cef_api_versions.h'), 'utf8');
    const match = versions.match(/^#define\s+CEF_API_VERSION_LAST\s+CEF_API_VERSION_(\d+)\s*$/m);
    if (!match || Number(match[1]) !== pin.apiVersion) {
      fail(`SDK API version mismatch: expected LAST ${pin.apiVersion}; found ${match?.[1] ?? 'missing'}`);
    }
    for (const notice of Object.values(item.notices)) {
      const file = path.join(root, notice.path);
      const actual = await digest(file, 'sha256');
      const bytes = (await readFile(file)).length;
      if (actual !== notice.sha256 || bytes !== notice.bytes) {
        fail(`${notice.path} mismatch: expected ${notice.bytes} bytes ${notice.sha256}; got ${bytes} bytes ${actual}`);
      }
    }
    if (!process.exitCode) console.log(`SDK verified: ${platform} ${item.artifact}; API ${pin.apiVersion}; notices match manifest`);
  }
} else if (command === 'verify-archive') {
  const [platform, archive] = args;
  const item = pin.platforms[platform];
  if (!item || !archive) {
    fail('Usage: pin.mjs verify-archive <windows-x64|macos-arm64|linux-x64|linux-arm64> <archive>');
  } else {
    const file = path.resolve(archive);
    const bytes = (await readFile(file)).length;
    const sha1 = await digest(file, 'sha1');
    const sha256 = await digest(file, 'sha256');
    if (bytes !== item.archiveBytes || sha1 !== item.checksums.sha1 || sha256 !== item.checksums.sha256) {
      fail(`Archive mismatch: expected ${item.archiveBytes} bytes SHA-1 ${item.checksums.sha1} SHA-256 ${item.checksums.sha256}; got ${bytes} bytes SHA-1 ${sha1} SHA-256 ${sha256}`);
    } else {
      console.log(`Archive verified: ${platform} ${bytes} bytes SHA-1 ${sha1} SHA-256 ${sha256}`);
    }
  }
} else {
  fail('Usage: pin.mjs <report|check|update|get|sdk-cache-path|cache-salt|verify-sdk|verify-archive> ...');
}

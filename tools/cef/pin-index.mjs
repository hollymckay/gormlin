// Reads the official CEF build index and answers "what is the newest build"
// for the pinned platforms. Shared by `check` and `update`.
export const INDEX_URL = 'https://cef-builds.spotifycdn.com/index.json';
export const PLATFORMS = {
  'windows-x64': 'windows64',
  'macos-arm64': 'macosarm64',
  'linux-x64': 'linux64',
  'linux-arm64': 'linuxarm64',
};

export async function fetchIndex() {
  const response = await fetch(INDEX_URL, {
    headers: { 'user-agent': 'Gormlin-CEF-Maintenance/2' },
    signal: AbortSignal.timeout(60000),
  });
  if (!response.ok) throw new Error(`${INDEX_URL}: HTTP ${response.status}`);
  return response.json();
}

function numericParts(cefVersion) {
  return cefVersion.split('+')[0].split('.').map(Number);
}

function compareCef(a, b) {
  const x = numericParts(a);
  const y = numericParts(b);
  for (let i = 0; i < Math.max(x.length, y.length); i++) {
    if ((x[i] ?? 0) !== (y[i] ?? 0)) return (x[i] ?? 0) - (y[i] ?? 0);
  }
  return 0;
}

// Every stable CEF build that has a minimal .tar.bz2 for every pinned platform,
// as { cefVersion, chromiumVersion, files: { platform: {name, sha1, size} } },
// ascending by CEF version.
export function stableBuilds(index) {
  const byVersion = new Map();
  for (const [platform, key] of Object.entries(PLATFORMS)) {
    for (const version of index[key]?.versions ?? []) {
      if (version.channel !== 'stable') continue;
      const file = version.files.find((f) => f.type === 'minimal' && f.name.endsWith('.tar.bz2'));
      if (!file) continue;
      const entry = byVersion.get(version.cef_version) ?? {
        cefVersion: version.cef_version,
        chromiumVersion: version.chromium_version,
        files: {},
      };
      entry.files[platform] = { name: file.name, sha1: file.sha1, size: file.size };
      byVersion.set(version.cef_version, entry);
    }
  }
  return [...byVersion.values()]
    .filter((b) => Object.keys(b.files).length === Object.keys(PLATFORMS).length)
    .sort((a, b) => compareCef(a.cefVersion, b.cefVersion));
}

export function newestOnChromiumLine(builds, chromiumVersion) {
  const major = chromiumVersion.split('.')[0];
  return builds.filter((b) => b.chromiumVersion.split('.')[0] === major).at(-1);
}

export function findBuild(builds, wanted) {
  const matches = builds.filter((b) => b.cefVersion === wanted || b.cefVersion.split('+')[0] === wanted);
  if (matches.length !== 1) {
    throw new Error(`CEF ${wanted}: ${matches.length} stable builds with every pinned platform's minimal artifact in the index`);
  }
  return matches[0];
}

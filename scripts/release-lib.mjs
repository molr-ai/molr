import { readFileSync } from 'node:fs';

export const platforms = JSON.parse(readFileSync(new URL('../release/platforms.json', import.meta.url))).platforms;
export const channels = ['stable', 'preview', 'nightly'];
export function nativeBuildMatrix(channel = 'stable') {
  if (!channels.includes(channel)) throw new Error('Unsupported build channel');
  return { include: [
    ...platforms.filter(p => p.channels.includes(channel)).map(({ runner, os, arch }) => ({ runner, os, arch })),
    { runner: 'windows-2025', os: 'win32', arch: 'amd64' },
  ] };
}
const base = '(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)';
const pattern = new RegExp(`^${base}(?:-((?:beta|rc)\\.(?:0|[1-9][0-9]*)|0\\.nightly\\.[1-9][0-9]{7}\\.(?:0|[1-9][0-9]*)\\.g[0-9a-f]{7,40}))?$`);
export const releaseVersionPattern = pattern.source;
export function releaseChannel(version) {
  if (typeof version !== 'string' || !pattern.test(version)) throw new Error(`Unsupported release version: ${version}`);
  return version.includes('-0.nightly.') ? 'nightly' : version.includes('-') ? 'preview' : 'stable';
}
export function compareVersions(a, b) {
  releaseChannel(a); releaseChannel(b);
  const [ac, ap] = a.split('-'), [bc, bp] = b.split('-');
  const compare = (x, y) => /^\d+$/.test(x) && /^\d+$/.test(y) ? (BigInt(x) > BigInt(y) ? 1 : BigInt(x) < BigInt(y) ? -1 : 0)
    : /^\d+$/.test(x) ? -1 : /^\d+$/.test(y) ? 1 : x.localeCompare(y, 'en');
  for (let i = 0; i < 3; i++) { const n = compare(ac.split('.')[i], bc.split('.')[i]); if (n) return n; }
  if (ap === bp) return 0;
  if (!ap || !bp) return ap ? -1 : 1;
  const x = ap.split('.'), y = bp.split('.');
  for (let i = 0; i < Math.min(x.length, y.length); i++) { const n = compare(x[i], y[i]); if (n) return n; }
  return Math.sign(x.length - y.length);
}
export function nightlyVersion(baseVersion, commit, date = new Date()) {
  if (releaseChannel(baseVersion) !== 'stable' || !/^[0-9a-f]{40}$/.test(commit)) throw new Error('Invalid nightly base or commit');
  const stamp = date.toISOString().replace(/[-:TZ.]/g, '');
  return `${baseVersion}-0.nightly.${stamp.slice(0, 8)}.${Number(stamp.slice(8, 14))}.g${commit.slice(0, 12)}`;
}
export function httpsURL(value) {
  if (typeof value !== 'string' || /[\s'"`]/.test(value)) throw new Error('Invalid public URL');
  const url = new URL(value);
  if (url.protocol !== 'https:' || url.username || url.password || url.hash) throw new Error('HTTPS public URL required');
  return url.href;
}
function requiredKeys(value, keys, path) {
  if (!value || typeof value !== 'object' || Array.isArray(value)) throw new Error(`Invalid manifest object: ${path}`);
  const missing = keys.filter(key => !Object.hasOwn(value, key));
  if (missing.length) throw new Error(`Missing manifest fields at ${path}: ${missing.join(', ')}`);
}
export function validateManifest(m) {
  const optional = Object.hasOwn(m, 'sandbox_protocol') ? ['sandbox_protocol'] : [];
  if (optional.length && (!Number.isSafeInteger(m.sandbox_protocol) || m.sandbox_protocol < 1)) throw new Error('Invalid sandbox protocol');
  requiredKeys(m, ['schema', 'version', 'channel', 'commit', 'published_at', 'notes_url', 'platforms', ...optional], 'manifest');
  const channel = releaseChannel(m.version);
  if (m.schema !== 1 || m.channel !== channel || !/^[0-9a-f]{40}$/.test(m.commit) || !Number.isFinite(Date.parse(m.published_at)) || !Array.isArray(m.platforms) || !m.platforms.length) throw new Error('Invalid release manifest');
  httpsURL(m.notes_url);
  const seen = new Set();
  for (const [index, p] of m.platforms.entries()) {
    requiredKeys(p, ['id', 'os', 'arch', 'label', 'aliases', 'requirements', 'file', 'sha256', 'url', 'checksum_url'], `platforms[${index}]`);
    requiredKeys(p.requirements, p.os === 'darwin' ? ['macos', 'packages'] : ['systemd', 'cgroup', 'packages'], `platforms[${index}].requirements`);
    const r = p.requirements;
    if (!r || !Array.isArray(r.packages) || r.packages.some(n => typeof n !== 'string' || !/^[a-z0-9][a-z0-9+.-]*$/.test(n))) throw new Error('Invalid platform requirements');
    if (p.os === 'linux') {
      if (!Number.isInteger(r.systemd) || r.systemd < 254 || r.cgroup !== 2) throw new Error('Invalid platform requirements');
    } else if (p.os === 'darwin') {
      if (typeof r.macos !== 'string' || !/^\d+\.\d+$/.test(r.macos) || r.systemd !== undefined || r.cgroup !== undefined) throw new Error('Invalid macOS requirements');
    } else throw new Error('Unsupported platform OS');
    if (!/^[a-z0-9]+-[a-z0-9]+$/.test(p.id) || p.id !== `${p.os}-${p.arch}` || seen.has(p.id) || !Array.isArray(p.aliases) || !p.aliases.length || p.aliases.some(a => !/^[a-z0-9_]+$/.test(a))) throw new Error('Invalid release platform');
    seen.add(p.id);
    if (p.file !== `molr_${m.version}_${p.os}_${p.arch}.tar.gz` || !/^[0-9a-f]{64}$/.test(p.sha256) || typeof p.label !== 'string' || !p.requirements) throw new Error('Invalid release asset');
    httpsURL(p.url); httpsURL(p.checksum_url);
  }
  return m;
}
export function selectChannels(releases) {
  const selected = Object.fromEntries(channels.map(c => [c, null]));
  for (const m of releases) {
    validateManifest(m);
    for (const c of m.channel === 'stable' ? ['stable', 'preview'] : [m.channel]) {
      if (!selected[c] || compareVersions(m.version, selected[c].version) > 0) selected[c] = m;
    }
  }
  return selected;
}

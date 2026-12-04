// One-off generator: reads the legacy PHP config files and emits config.json.
// Kept out of the build (this file is deleted after use).
const fs = require('fs');
const path = require('path');

const root = 'C:/后端go/_src/backend/docroot/AMmusic';
const read = (p) => fs.readFileSync(p, 'utf8');
const sec = read(path.join(root, 'security/config.php'));
const sy = read(path.join(root, 'sy/config.php'));
const qs = read(path.join(root, 'qs/qs_config.php'));
const sys = read(path.join(root, 'System/config.php'));
const uploadSrc = read(path.join(root, 'Upload.php'));
const xkKeyRaw = read(path.join(root, 'xk/data/refresh_key.php'));
const roomCfg = read(path.join(root, 'src/config.php'));

const section = (name) => {
  const m = sec.match(new RegExp(`'${name}'\\s*=>\\s*\\[([\\s\\S]*?)\\n\\s*\\]`));
  return m ? m[1] : '';
};
const keyring = {};
for (const m of section('keyring').matchAll(/'([^']+)'\s*=>\s*'([^']*)'/g)) keyring[m[1]] = m[2];
const rawSettings = {};
for (const m of section('settings').matchAll(/'([^']+)'\s*=>\s*([^,\n]+)/g)) {
  let v = m[2].trim().replace(/\/\/.*$/, '').trim();
  if (v === 'true') v = true; else if (v === 'false') v = false;
  else if (/^-?\d+$/.test(v)) v = Number(v);
  else v = v.replace(/^'|'$/g, '');
  rawSettings[m[1]] = v;
}
const phpObj = (src, re) => {
  const out = {};
  for (const m of src.matchAll(re)) out[m[1]] = m[2];
  return out;
};
const syConsts = phpObj(sy, /const\s+(MUSIC_[A-Z_]+)\s*=\s*'([^']*)'/g);
const qsCfg = phpObj(qs, /'([A-Z_]+)'\s*=>\s*'([^']*)'/g);
const adminPwd = (sys.match(/const\s+ADMIN_PASSWORD\s*=\s*'([^']*)'/g) || []).map(s => s.match(/'([^']*)'/)[1])[0] || '';
const uploadTok = (uploadSrc.match(/const\s+UPLOAD_TOKEN\s*=\s*'([^']*)'/) || [])[1] || '';
const xkKey = (xkKeyRaw.match(/return\s+'([^']*)'/) || [])[1] || '';
const dbUser = (roomCfg.match(/'room_db_user'\]\s*=\s*getenv\('ROOM_DB_USER'\)\s*\?:\s*'([^']*)'/) || [])[1] || '';
const dbPass = (roomCfg.match(/'room_db_password'\]\s*=\s*getenv\('ROOM_DB_PASSWORD'\)\s*\?:\s*'([^']*)'/) || [])[1] || '';
const dbName = (roomCfg.match(/dbname=([^;']+)/) || [])[1] || '';

const cfg = {
  addr: '0.0.0.0:8300',
  urlPrefixes: ['/Music'],
  dataDir: 'data',
  mysqlDsn: `mysql:${dbUser}:${dbPass}@tcp(127.0.0.1:3306)/${dbName}?parseTime=true&loc=UTC&charset=utf8mb4`,
  redisAddr: '127.0.0.1:6379',
  redisPassword: '',
  redisDb: 0,
  redisPoolSize: 32,
  security: {
    appId: 'am',
    keyring,
    ticketTtl: rawSettings.ticket_ttl ?? 604800,
    signSkew: rawSettings.sign_skew ?? 300,
    nonceTtl: rawSettings.nonce_ttl ?? 600,
    rateWindow: rawSettings.rate_window ?? 10,
    ratePerDevice: rawSettings.rate_per_device ?? 60,
    ratePerIp: rawSettings.rate_per_ip ?? 150,
    ratePerWeb: rawSettings.rate_per_web ?? 30,
    webTicketTtl: rawSettings.web_ticket_ttl ?? 43200,
    rateStrikes: rawSettings.rate_strikes ?? 5,
    banSeconds: rawSettings.ban_seconds ?? 900,
    enforce: rawSettings.enforce !== false,
    legacyGraceUntil: rawSettings.legacy_grace_until ?? 0,
    legacyRatePerIp: rawSettings.legacy_rate_per_ip ?? 30,
    actKeyDaily: rawSettings.act_key_daily ?? 600,
    actIpDaily: rawSettings.act_ip_daily ?? 8,
    actFpDaily: rawSettings.act_fp_daily ?? 3,
    adminToken: rawSettings.admin_token || '',
  },
  upstream: { maxIdlePerHost: 128 },
  qishui: {
    signerUrl: qsCfg.SIGNER_URL || 'http://127.0.0.1:8899',
    signerToken: qsCfg.SIGNER_TOKEN || '',
    deviceId: qsCfg.DEVICE_ID || '7232527872133272040',
    streamToken: qsCfg.STREAM_TOKEN || '',
    cacheDir: 'data/qishui/cache',
  },
  bodian: {
    credentialsFile: 'data/bodian/credentials.json',
    adminTokenFile: 'data/bodian/admin_token.txt',
    upstreamBase: 'https://bd-api.kuwo.cn/api/',
  },
  qqCookie: '',
  wyCookie: '',
  sy: { qqCookie: syConsts.MUSIC_QQ_COOKIE || '', wyCookie: syConsts.MUSIC_NETEASE_COOKIE || '' },
  accounts: { apiBaseUrl: '', announcementRefreshMinutes: 10, cloudLibrary: true, downloads: true },
  system: { adminPassword: adminPwd },
  xk: { dataDir: 'data/xk', refreshKey: xkKey },
  ffmpegPath: 'ffmpeg',
  uploadToken: uploadTok,
  uploadDir: 'data/uploads',
  adminToken: rawSettings.admin_token || '',
};

fs.mkdirSync('data/cookies', { recursive: true });
fs.writeFileSync('config.json', JSON.stringify(cfg, null, 2));

function copy(src, dst) {
  try { fs.copyFileSync(src, dst); } catch (e) { console.error('copy failed', src); }
}
copy(path.join(root, 'qq/cookies.txt'), 'data/cookies/qqCookie.txt');
copy(path.join(root, 'wy/cookie.txt'), 'data/cookies/wyCookie.txt');
copy(path.join(root, 'wy/cookie_qr.txt'), 'data/cookies/wyQrCookie.txt');
copy(path.join(root, 'qs/qs_cookie.php'), 'data/qishui/cookie.txt');
fs.mkdirSync('data/bodian', { recursive: true });
copy('C:/后端go/_src/bodian/data/credentials.json', 'data/bodian/credentials.json');
copy('C:/后端go/_src/bodian/data/admin_token.txt', 'data/bodian/admin_token.txt');
console.log('config.json written');

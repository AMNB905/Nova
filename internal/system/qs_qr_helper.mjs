// Qishui Passport Web QR helper.
//
// Runs the official Passport Web security SDK inside a locally hosted page whose
// origin is api.qishui.com. The Go admin API talks to this helper over JSON lines
// on stdin/stdout, one long-lived helper per QR login ticket.
//
// Supported commands:
//   { id, cmd: "create", trace, next }  -> QR image data URL + polling token
//   { id, cmd: "check" }                -> waiting / scanned / confirmed / expired / failed
//   { id, cmd: "close" }                -> release browser and exit

import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import crypto from 'node:crypto';
import net from 'node:net';
import readline from 'node:readline';
import { spawn, spawnSync } from 'node:child_process';

const AUTH_PREFIX = 'https://api.qishui.com/.__nova_qs_auth__/';
const SEED_URL = AUTH_PREFIX + 'security_seed.html';
const HOST_URL = AUTH_PREFIX + 'security_host.html';
const GLUE_URL = 'https://lf-headquarters-speed.yhgfb-cn-static.com/obj/rc-client-security/web/glue/1.0.0.36/sdk-glue.js';
const BDMS_URL = 'https://lf-headquarters-speed.yhgfb-cn-static.com/obj/rc-client-security/web/stable/1.0.0.41/bdms.js';
const AID = '386088';
const APP_VERSION = '3.5.2';
const PASSPORT_SDK_VERSION = '2.4.13';
const VERIFY_SDK_VERSION = '1.0.29';
const SECURE_SDK_VERSION = '3.3.5';
const BDMS_VERSION = '1.0.0.41';
const RATE_LIMIT_COOLDOWN_MS = 5000;
const SESSION_COOKIE_NAMES = ['sessionid', 'sessionid_ss', 'sid_guard', 'sid_tt'];
const COOKIE_DOMAIN_SUFFIXES = ['qishui.com', 'douyin.com'];
const USER_AGENT = 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) SodaMusic/3.2.1 Chrome/136.0.7103.59 Electron/36.4.0-rs.22.release.main.1 TTElectron/36.4.0-rs.22.release.main.1 Safari/537.36';

const HOST_HTML = `<!doctype html><html><head><meta charset="utf-8"><script src="/.__nova_qs_auth__/sdk-glue.js"></script><script>
window._SdkGlueInit({ self: { aid: 386088, pageId: 24554 }, bdms: { aid: 386088, paths: ['/passport'] } });
const xor5Hex = value => { let out = ''; for (const b of new TextEncoder().encode(String(value))) out += (b ^ 5).toString(16); return out; };
async function storageInfo() {
  let usage, quota;
  try { const e = await navigator.storage.estimate(); usage = e.usage; quota = e.quota; } catch (_) {}
  let size = 0;
  try { for (const k in localStorage) if (Object.prototype.hasOwnProperty.call(localStorage, k)) size += localStorage[k].length; } catch (_) { size = -1; }
  return {
    indexedDB: { idb: typeof indexedDB, open: indexedDB && typeof indexedDB.open, indexedDB: typeof indexedDB, IDBKeyRange: typeof IDBKeyRange, openDatabase: typeof window.openDatabase, isSafari: false, hasFetch: typeof fetch === 'function' && fetch.toString().includes('[native code') },
    localStorage: { isSupportLStorage: true, size, write: true },
    storageQuotaStatus: { usage, quota, isPrivate: Boolean(quota && quota < 120000000) },
  };
}
function graphicsInfo() {
  try {
    const c = document.createElement('canvas');
    const gl = c.getContext('webgl') || c.getContext('experimental-webgl');
    const d = gl && gl.getExtension('WEBGL_debug_renderer_info');
    return { vendor: gl && gl.getParameter(d && d.UNMASKED_VENDOR_WEBGL), renderer: gl && gl.getParameter(d && d.UNMASKED_RENDERER_WEBGL) };
  } catch (_) { return {}; }
}
window.__novaBrowserInfo = async function () {
  let permissions = [];
  try { const p = await navigator.permissions.query({ name: 'notifications' }); permissions = [{ name: 'notifications', state: p.state }]; } catch (_) {}
  const nav = performance.getEntries()[0] || {};
  const info = {
    hardwareConcurrency: navigator.hardwareConcurrency,
    webdriver: Boolean(navigator.webdriver || /headless/i.test(navigator.userAgent)),
    chromedriver: false, shelldriver: false,
    plugins: navigator.plugins ? navigator.plugins.length : 0,
    permissions, innerHeight: window.innerHeight, innerWidth: window.innerWidth,
    outerHeight: window.outerHeight, outerWidth: window.outerWidth,
    stoargeStatus: await storageInfo(), webgl: graphicsInfo(),
    notificationPermission: window.Notification ? Notification.permission : 'none',
    performance: {
      timeOrigin: performance.timeOrigin,
      usedJSHeapSize: performance.memory ? performance.memory.usedJSHeapSize : 'unsupport',
      navigationTiming: {
        decodedBodySize: nav.decodedBodySize, entryType: nav.entryType, initiatorType: nav.initiatorType,
        name: nav.name, renderBlockingStatus: nav.renderBlockingStatus,
        serverTiming: (nav.serverTiming || []).map(x => x.name).join(','), guleStart: 'none', guleDuration: 'none',
      },
    },
    request_host: 'resources', request_pathname: '/main.asar/main.html',
    browser: { t: String(Date.now()).split('').reverse().join(''), bit_protocol: 'false', bit_helper: false },
  };
  return { encrypted: xor5Hex(JSON.stringify(info)) };
};
window.__novaGetBrowserInfo = () => window.__novaBrowserInfo();
window.__novaPassportRequest = request => new Promise(resolve => {
  try {
    const xhr = new XMLHttpRequest();
    xhr.open(request.method || 'GET', request.url, true);
    for (const [name, value] of Object.entries(request.headers || {})) {
      if (/^(user-agent|referer|origin)$/i.test(name)) continue;
      try { xhr.setRequestHeader(name, String(value)); } catch (_) {}
    }
    xhr.timeout = request.timeout || 30000;
    xhr.onload = () => resolve(JSON.stringify({ status: xhr.status, body: xhr.responseText, responseURL: xhr.responseURL, headers: xhr.getAllResponseHeaders() }));
    xhr.onerror = () => resolve(JSON.stringify({ error: 'network' }));
    xhr.ontimeout = () => resolve(JSON.stringify({ error: 'timeout' }));
    xhr.send(request.body == null ? null : request.body);
  } catch (error) { resolve(JSON.stringify({ error: String((error && error.message) || error) })); }
});
window.__novaSecurityReady = () => Boolean(window.bdms && window._sdkGlueVersionMap && window._sdkGlueVersionMap.bdmsVersion);
</script></head><body></body></html>`;

let logStream = process.stderr;
function log(...args) { try { logStream.write('[qishui-qr] ' + args.map(String).join(' ') + '\n'); } catch (_) {} }
function sleep(ms) { return new Promise(resolve => setTimeout(resolve, ms)); }
function md5Hex(s) { return crypto.createHash('md5').update(s).digest('hex'); }
function randomHex(bytes) { return crypto.randomBytes(bytes).toString('hex'); }
function randomDigits(length, firstMax) {
  let out = String(1 + crypto.randomInt(firstMax));
  while (out.length < length) out += String(crypto.randomInt(10));
  return out;
}
function truthyFlag(value) {
  const v = String(value ?? '').trim().toLowerCase();
  return v === 'true' || v === '1';
}
function isSessionCookieName(name) { return SESSION_COOKIE_NAMES.includes(name); }

function browserCandidates() {
  const out = [];
  if (process.env.NOVA_BROWSER) out.push(process.env.NOVA_BROWSER);
  if (process.platform === 'win32') {
    const pf86 = process.env['ProgramFiles(x86)'] || 'C:\\Program Files (x86)';
    const pf = process.env.ProgramFiles || 'C:\\Program Files';
    const local = process.env.LOCALAPPDATA || '';
    out.push(
      path.join(pf86, 'Microsoft', 'Edge', 'Application', 'msedge.exe'),
      path.join(pf, 'Microsoft', 'Edge', 'Application', 'msedge.exe'),
      path.join(pf, 'Google', 'Chrome', 'Application', 'chrome.exe'),
      path.join(pf86, 'Google', 'Chrome', 'Application', 'chrome.exe'),
      path.join(local, 'Google', 'Chrome', 'Application', 'chrome.exe'),
    );
  } else if (process.platform === 'darwin') {
    out.push('/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge', '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome');
  } else {
    for (const name of ['microsoft-edge', 'google-chrome', 'chromium', 'chromium-browser']) {
      const found = spawnSync('which', [name], { encoding: 'utf8' });
      if (found.status === 0 && found.stdout.trim()) out.push(found.stdout.trim());
    }
  }
  return [...new Set(out.filter(Boolean))].filter(p => { try { return fs.existsSync(p); } catch { return false; } });
}

async function loadPinnedScript(url, size, sha256) {
  const cacheDir = path.join(os.tmpdir(), 'nova-qishui-qr-cache');
  fs.mkdirSync(cacheDir, { recursive: true });
  const cacheFile = path.join(cacheDir, sha256 + '.js');
  const verify = buf => buf.length === size && crypto.createHash('sha256').update(buf).digest('hex') === sha256;
  try {
    const cached = fs.readFileSync(cacheFile);
    if (verify(cached)) return cached;
  } catch (_) {}
  const resp = await fetch(url, { signal: AbortSignal.timeout(20000) });
  if (!resp.ok) throw new Error('安全组件下载失败（HTTP ' + resp.status + '）');
  const buf = Buffer.from(await resp.arrayBuffer());
  if (!verify(buf)) throw new Error('安全组件校验失败');
  try { fs.writeFileSync(cacheFile, buf); } catch (_) {}
  return buf;
}

class PassportBrowser {
  constructor() {
    this.ws = null;
    this.nextId = 1;
    this.pending = new Map();
    this.scripts = new Map();
    this.edge = null;
    this.userDataDir = '';
    this.encrypted = '';
    this.identity = {
      deviceId: randomDigits(16, 8),
      installId: randomDigits(15, 8),
      verifyPortraitId: crypto.randomUUID() + '.login',
      msToken: crypto.randomBytes(88).toString('base64url') + '==',
    };
  }

  async start() {
    const [glue, bdms] = await Promise.all([
      loadPinnedScript(GLUE_URL, 94515, '42f03c3d8f25c3b4f8c499b456999377b1a9d7c5238a0a95d252d6a64ae91b13'),
      loadPinnedScript(BDMS_URL, 238184, 'dd918a8d2028d68b47407e205eae01d9d674daa51013bc6c5efc0573e4b0a8e0'),
    ]);
    this.scripts.set(GLUE_URL, glue);
    this.scripts.set(BDMS_URL, bdms);
    const browsers = browserCandidates();
    if (!browsers.length) throw new Error('未找到可用的 Microsoft Edge 或 Chrome 浏览器');
    this.userDataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'nova-qishui-qr-'));
    this.edge = spawn(browsers[0], [
      '--headless=new', '--disable-gpu', '--no-first-run', '--no-default-browser-check',
      '--disable-blink-features=AutomationControlled', '--disable-background-networking',
      '--remote-debugging-port=0', `--user-data-dir=${this.userDataDir}`,
      '--window-size=980,760', 'about:blank',
    ], { stdio: 'ignore', windowsHide: true });
    this.edge.on('exit', () => { this.edge = null; });
    const portFile = path.join(this.userDataDir, 'DevToolsActivePort');
    let port = 0;
    for (let i = 0; i < 120 && !port; i++) {
      await sleep(100);
      try { port = Number(fs.readFileSync(portFile, 'utf8').trim().split(/\r?\n/)[0]); } catch (_) {}
    }
    if (!port) throw new Error('汽水登录浏览器启动超时');
    let wsUrl = '';
    for (let i = 0; i < 60 && !wsUrl; i++) {
      try {
        const list = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
        wsUrl = (list.find(x => x.type === 'page') || {}).webSocketDebuggerUrl || '';
      } catch (_) {}
      if (!wsUrl) await sleep(100);
    }
    if (!wsUrl) throw new Error('汽水登录浏览器页面初始化失败');
    await new Promise((resolve, reject) => {
      const ws = new WebSocket(wsUrl);
      this.ws = ws;
      ws.addEventListener('open', resolve);
      ws.addEventListener('error', () => reject(new Error('浏览器调试通道连接失败')));
      ws.addEventListener('message', ev => this.onMessage(ev));
    });
    await this.send('Page.enable');
    await this.send('Runtime.enable');
    await this.send('Network.enable');
    await this.send('Network.setUserAgentOverride', { userAgent: USER_AGENT, acceptLanguage: 'zh-CN,zh;q=0.9' });
    await this.send('Page.addScriptToEvaluateOnNewDocument', { source: `Object.defineProperty(navigator,'webdriver',{get:()=>false});` });
    await this.send('Fetch.enable', { patterns: [
      { urlPattern: AUTH_PREFIX + '*' },
      { urlPattern: 'https://lf-headquarters-speed.yhgfb-cn-static.com/*' },
    ] });
    await this.navigate(SEED_URL);
    await this.eval(`localStorage.setItem('xmst', ${JSON.stringify(this.identity.msToken)}); localStorage.setItem('xmsty', ${JSON.stringify(this.identity.msToken)}); true`);
    await this.navigate(HOST_URL);
    let ready = false;
    for (let i = 0; i < 200; i++) {
      ready = await this.eval('Boolean(window.__novaSecurityReady && window.__novaSecurityReady())');
      if (ready) break;
      await sleep(100);
    }
    if (!ready) throw new Error('汽水登录安全组件初始化超时');
    const info = await this.eval('window.__novaGetBrowserInfo()');
    this.encrypted = info && info.encrypted;
    if (!this.encrypted) throw new Error('汽水登录浏览器信息生成失败');
  }

  onMessage(ev) {
    let msg;
    try { msg = JSON.parse(typeof ev.data === 'string' ? ev.data : Buffer.from(ev.data).toString()); } catch { return; }
    if (msg.id) {
      const p = this.pending.get(msg.id);
      if (!p) return;
      this.pending.delete(msg.id);
      if (msg.error) p.reject(new Error(msg.error.message || '浏览器命令失败'));
      else p.resolve(msg.result);
      return;
    }
    if (msg.method === 'Fetch.requestPaused') {
      this.onRequestPaused(msg.params).catch(err => log('intercept', err && err.message || err));
    }
  }

  async onRequestPaused(params) {
    const url = params.request.url;
    const clean = url.split('?')[0];
    let body = null;
    let mime = 'application/javascript';
    if (clean === SEED_URL) {
      body = Buffer.from('<!doctype html><html><head><meta charset="utf-8"></head><body></body></html>');
      mime = 'text/html';
    } else if (clean === HOST_URL) {
      body = Buffer.from(HOST_HTML);
      mime = 'text/html';
    } else if (clean === GLUE_URL || clean === AUTH_PREFIX + 'sdk-glue.js') {
      body = this.scripts.get(GLUE_URL);
    } else if (clean === BDMS_URL) {
      body = this.scripts.get(BDMS_URL);
    }
    try {
      if (body) {
        await this.send('Fetch.fulfillRequest', {
          requestId: params.requestId,
          responseCode: 200,
          responseHeaders: [
            { name: 'Content-Type', value: mime + '; charset=utf-8' },
            { name: 'Cache-Control', value: 'no-store' },
          ],
          body: body.toString('base64'),
        });
      } else {
        await this.send('Fetch.continueRequest', { requestId: params.requestId });
      }
    } catch (_) {}
  }

  send(method, params = {}) {
    return new Promise((resolve, reject) => {
      if (!this.ws || this.ws.readyState !== 1) return reject(new Error('浏览器连接已关闭'));
      const id = this.nextId++;
      const timer = setTimeout(() => {
        if (this.pending.delete(id)) reject(new Error('浏览器响应超时'));
      }, 45000);
      this.pending.set(id, {
        resolve: v => { clearTimeout(timer); resolve(v); },
        reject: err => { clearTimeout(timer); reject(err); },
      });
      try { this.ws.send(JSON.stringify({ id, method, params })); } catch (err) { clearTimeout(timer); this.pending.delete(id); reject(err); }
    });
  }

  async navigate(url) {
    const loaded = new Promise(resolve => {
      const handler = ev => {
        let msg;
        try { msg = JSON.parse(ev.data); } catch { return; }
        if (msg.method === 'Page.loadEventFired') { this.ws.removeEventListener('message', handler); resolve(); }
      };
      this.ws.addEventListener('message', handler);
    });
    await this.send('Page.navigate', { url });
    await Promise.race([loaded, sleep(15000)]);
    await sleep(120);
  }

  async eval(expression) {
    const r = await this.send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true });
    if (r.exceptionDetails) throw new Error('页面脚本执行失败：' + String((r.exceptionDetails.exception && r.exceptionDetails.exception.description) || r.exceptionDetails.text || '').slice(0, 200));
    return r.result ? r.result.value : undefined;
  }

  async clearSessionCookies() {
    const all = await this.send('Network.getAllCookies');
    for (const c of all.cookies || []) {
      if (COOKIE_DOMAIN_SUFFIXES.some(s => (c.domain || '').replace(/^\./, '').endsWith(s)) && isSessionCookieName(c.name)) {
        await this.send('Network.deleteCookies', { name: c.name, domain: c.domain, path: c.path });
      }
    }
  }

  async setBizTraceCookie(trace) {
    await this.send('Network.setCookie', {
      name: 'biz_trace_id', value: trace, url: 'https://api.qishui.com/', path: '/', secure: true, sameSite: 'Lax',
    });
  }

  baseQuery(trace) {
    return {
      passport_jssdk_version: PASSPORT_SDK_VERSION,
      passport_jssdk_type: 'normal',
      is_from_ttaccountsdk: '1',
      aid: AID,
      language: 'zh',
      account_sdk_source: 'web',
      p_js_v: PASSPORT_SDK_VERSION,
      p_js_t: 'pro',
      p_zt: SECURE_SDK_VERSION,
      p_ver: VERIFY_SDK_VERSION,
      request_host: 'app%3A%2F%2Fresources',
      p_bd: BDMS_VERSION,
      biz_trace_id: trace,
      is_new_login: '1',
      is_from_iesaccountsaas: '1',
      device_id: this.identity.deviceId,
      install_id: this.identity.installId,
      did: this.identity.deviceId,
      iid: this.identity.installId,
      device_platform: 'PC',
      version_code: APP_VERSION,
      account_sdk_source_info: this.encrypted,
      msToken: this.identity.msToken,
    };
  }

  async passportRequest(method, pathname, params, form, trace) {
    const url = new URL('https://api.qishui.com' + pathname);
    const query = { ...this.baseQuery(trace), ...(params || {}) };
    for (const [k, v] of Object.entries(query)) url.searchParams.append(k, String(v));
    const traceId = randomHex(16);
    const headers = {
      Accept: 'application/json, text/javascript',
      'x-tt-passport-verify-portrait': this.identity.verifyPortraitId,
      'x-tt-passport-trace-id': trace,
      'x-tt-trace-id': `00-${traceId}-${traceId.slice(0, 16)}-01`,
    };
    let body = null;
    if (form) {
      body = new URLSearchParams(form).toString();
      headers['Content-Type'] = 'application/x-www-form-urlencoded';
      headers['x-ss-stub'] = md5Hex(body).toUpperCase();
    }
    const payload = JSON.stringify({ method, url: url.toString(), headers, body, timeout: 30000 });
    const raw = await this.eval(`window.__novaPassportRequest(${payload})`);
    const res = JSON.parse(raw);
    if (res.error) throw new Error('汽水登录网络请求失败（' + res.error + '）');
    let signed;
    try { signed = new URL(res.responseURL); } catch (_) { throw new Error('汽水登录返回地址异常'); }
    const aBogus = signed.searchParams.get('a_bogus') || '';
    const signedMs = signed.searchParams.get('msToken') || '';
    if (!aBogus || !signedMs) throw new Error('汽水登录安全参数注入失败');
    return res;
  }

  async cookieHeader(extra) {
    const all = await this.send('Network.getAllCookies');
    const merged = new Map();
    for (const [k, v] of extra || []) if (k && v) merged.set(k, v);
    for (const c of all.cookies || []) {
      const domain = (c.domain || '').replace(/^\./, '');
      if (COOKIE_DOMAIN_SUFFIXES.some(s => domain.endsWith(s)) && c.name && c.value) merged.set(c.name, c.value);
    }
    return [...merged.entries()].map(([k, v]) => `${k}=${v}`).join('; ');
  }

  async stop() {
    try { this.ws && this.ws.close(); } catch (_) {}
    if (this.edge && this.edge.pid) {
      try {
        if (process.platform === 'win32') spawnSync('taskkill', ['/PID', String(this.edge.pid), '/T', '/F'], { stdio: 'ignore', windowsHide: true });
        else this.edge.kill('SIGKILL');
      } catch (_) {}
    }
    this.edge = null;
    await sleep(150);
    try { if (this.userDataDir) fs.rmSync(this.userDataDir, { recursive: true, force: true }); } catch (_) {}
  }
}

const state = {
  browser: null,
  trace: '',
  nextUrl: 'https://api.qishui.com',
  token: '',
  isFrontier: false,
  everScanned: false,
  cooldownUntil: 0,
  confirmed: false,
  extraCookies: new Map(),
  closing: false,
};

function safeNextUrl(value) {
  try {
    const u = new URL(String(value || ''));
    if (u.protocol === 'https:' && (u.hostname === 'qishui.com' || u.hostname.endsWith('.qishui.com') || u.hostname.endsWith('.douyin.com'))) return u.toString();
  } catch (_) {}
  return 'https://api.qishui.com';
}

function verificationRequired(root, data) {
  return Number(data.error_code) === 2046 || Number(root.error_code) === 2046;
}

async function handleCreate(cmd) {
  if (!state.browser) {
    const browser = new PassportBrowser();
    await browser.start();
    state.browser = browser;
  }
  state.trace = String(cmd.trace || '').trim() || randomHex(4);
  state.nextUrl = safeNextUrl(cmd.next);
  state.token = '';
  state.isFrontier = false;
  state.everScanned = false;
  state.cooldownUntil = 0;
  state.confirmed = false;
  state.extraCookies = new Map();
  await state.browser.clearSessionCookies();
  await state.browser.setBizTraceCookie(state.trace);
  const res = await state.browser.passportRequest('GET', '/passport/web/get_qrcode/', {
    next: state.nextUrl,
    need_logo: 'false',
    need_short_url: 'false',
  }, null, state.trace);
  let root;
  try { root = JSON.parse(res.body); } catch (_) { throw new Error('汽水登录服务返回格式异常'); }
  const data = root.data && typeof root.data === 'object' ? root.data : root;
  const errorCode = Number(data.error_code ?? root.error_code ?? 0);
  if (verificationRequired(root, data)) {
    return { ok: false, verificationRequired: true, message: '汽水要求完成安全验证，请稍后重试' };
  }
  if (errorCode !== 0) {
    return { ok: false, message: String(data.description || data.desc_url || ('汽水二维码创建失败（' + errorCode + '）')).trim() };
  }
  const token = String(data.token || '').trim();
  if (!token) return { ok: false, message: '汽水二维码缺少确认凭据' };
  const qrcode = String(data.qrcode || '').trim();
  if (!qrcode.startsWith('data:image/')) return { ok: false, message: '汽水二维码图片为空' };
  state.token = token;
  state.isFrontier = truthyFlag(data.is_frontier);
  const expireSeconds = Number(data.expire_time || 0);
  const expiresAt = expireSeconds > 0 ? expireSeconds * 1000 : Date.now() + 4 * 60_000;
  return {
    ok: true,
    token: state.token,
    qrcode,
    qrcodeIndexUrl: String(data.qrcode_index_url || ''),
    isFrontier: state.isFrontier,
    expiresAt: Math.min(expiresAt, Date.now() + 5 * 60_000),
  };
}

async function followRedirectForCookies(url) {
  try {
    const u = new URL(url);
    const host = u.hostname.toLowerCase();
    if (u.protocol !== 'https:' || !(host === 'qishui.com' || host.endsWith('.qishui.com') || host.endsWith('.douyin.com'))) return;
    await state.browser.eval(`fetch(${JSON.stringify(url)}, { credentials: 'include', redirect: 'follow' }).then(() => true).catch(() => true)`);
  } catch (_) {}
}

async function handleCheck() {
  if (!state.browser || !state.token) return { ok: false, status: 'expired', message: '二维码已过期，请重新生成' };
  if (state.confirmed) return { ok: true, status: 'confirmed', cookies: await state.browser.cookieHeader(state.extraCookies) };
  const now = Date.now();
  if (now < state.cooldownUntil) {
    return { ok: true, status: state.everScanned ? 'scanned' : 'waiting', rateLimited: true };
  }
  const form = {
    need_logo: 'false',
    need_short_url: 'false',
    is_frontier: state.isFrontier ? 'true' : 'false',
    token: state.token,
    is_new_login: '1',
    next: state.nextUrl,
  };
  let res;
  try {
    res = await state.browser.passportRequest('POST', '/passport/web/check_qrconnect/', {}, form, state.trace);
  } catch (err) {
    return { ok: false, status: 'failed', message: String((err && err.message) || err) };
  }
  let root;
  try { root = JSON.parse(res.body); } catch (_) { return { ok: false, status: 'failed', message: '汽水登录状态返回格式异常' }; }
  const data = root.data && typeof root.data === 'object' ? root.data : root;
  const sessionCookie = String(data.session_cookie || '').trim();
  if (sessionCookie) {
    for (const part of sessionCookie.split(';')) {
      const i = part.indexOf('=');
      if (i > 0) {
        const k = part.slice(0, i).trim();
        const v = part.slice(i + 1).trim();
        if (k && v) state.extraCookies.set(k, v);
      }
    }
  }
  const errorCode = Number(data.error_code ?? root.error_code ?? 0);
  const status = String(data.status || '').trim().toLowerCase();
  const loggedIn = truthyFlag(data.logged_in) || ['3', 'confirmed', 'success'].includes(status);
  if (verificationRequired(root, data)) {
    return { ok: false, status: 'verify_required', errorCode: 2046, message: '汽水要求完成安全验证，请稍后重新生成二维码' };
  }
  const cookieText = await state.browser.cookieHeader(state.extraCookies);
  let hasSession = SESSION_COOKIE_NAMES.some(name => new RegExp('(?:^|;\\s*)' + name + '=').test(cookieText));
  if ((errorCode === 2 || ['expired', 'timeout', '5'].includes(status)) && !loggedIn) {
    return { ok: true, status: 'expired', message: '二维码已过期，请重新生成' };
  }
  if (errorCode === 7 && !loggedIn) {
    state.cooldownUntil = Date.now() + RATE_LIMIT_COOLDOWN_MS;
    return { ok: true, status: state.everScanned ? 'scanned' : 'waiting', rateLimited: true };
  }
  if (errorCode !== 0 && !(errorCode === 7 && loggedIn && hasSession)) {
    return { ok: false, status: 'failed', errorCode, message: `汽水扫码确认失败（${errorCode}），请重新生成二维码` };
  }
  if (loggedIn) {
    if (!hasSession) {
      const redirectUrl = String(data.redirect_url || '').trim();
      if (redirectUrl) {
        await followRedirectForCookies(redirectUrl);
        const after = await state.browser.cookieHeader(state.extraCookies);
        hasSession = SESSION_COOKIE_NAMES.some(name => new RegExp('(?:^|;\\s*)' + name + '=').test(after));
      }
    }
    if (!hasSession) {
      return { ok: false, status: 'failed', message: '汽水授权完成，但未返回账号会话，请重新生成二维码' };
    }
    state.confirmed = true;
    return { ok: true, status: 'confirmed', cookies: await state.browser.cookieHeader(state.extraCookies) };
  }
  if (['2', 'scanned'].includes(status)) {
    state.everScanned = true;
    return { ok: true, status: 'scanned' };
  }
  return { ok: true, status: 'waiting' };
}

let replyStream = process.stdout;
function writeReply(obj) {
  replyStream.write(JSON.stringify(obj) + '\n');
}

async function handleCommand(cmd) {
  const id = cmd.id;
  try {
    if (cmd.cmd === 'create') {
      const r = await handleCreate(cmd);
      writeReply({ id, ...r });
    } else if (cmd.cmd === 'check') {
      const r = await handleCheck();
      writeReply({ id, ...r });
    } else if (cmd.cmd === 'close') {
      state.closing = true;
      if (state.browser) await state.browser.stop();
      state.browser = null;
      writeReply({ id, ok: true });
      setTimeout(() => process.exit(0), 30);
    } else {
      writeReply({ id, ok: false, message: 'unknown command' });
    }
  } catch (err) {
    writeReply({ id, ok: false, message: String((err && err.message) || err) });
  }
}

let inputStream = process.stdin;
const tcpArg = process.argv.indexOf('--tcp-port');
const tcpFileArg = process.argv.indexOf('--tcp-port-file');
let tcpPort = 0;
if (tcpArg !== -1) {
  tcpPort = Number(process.argv[tcpArg + 1]) || 0;
} else if (tcpFileArg !== -1) {
  try { tcpPort = Number(fs.readFileSync(process.argv[tcpFileArg + 1], 'utf8').trim()) || 0; } catch (_) {}
}
if (tcpPort > 0) {
  const sock = net.connect(tcpPort, '127.0.0.1');
  sock.setEncoding('utf8');
  replyStream = sock;
  logStream = { write() {} };
  inputStream = sock;
  const shutdown = async () => {
    try { if (state.browser) await state.browser.stop(); } catch (_) {}
    process.exit(0);
  };
  sock.on('error', shutdown);
  sock.on('close', shutdown);
}
const rl = readline.createInterface({ input: inputStream, crlfDelay: Infinity });
let chain = Promise.resolve();
rl.on('line', line => {
  const text = line.trim();
  if (!text) return;
  let cmd;
  try { cmd = JSON.parse(text); } catch (_) { return; }
  chain = chain.then(() => handleCommand(cmd));
});
rl.on('close', async () => {
  try { if (state.browser) await state.browser.stop(); } catch (_) {}
  process.exit(0);
});
process.on('SIGTERM', async () => { try { if (state.browser) await state.browser.stop(); } catch (_) {} process.exit(0); });
process.on('uncaughtException', err => { log('fatal', err && err.stack || err); try { writeReply({ ok: false, message: String((err && err.message) || err) }); } catch (_) {} });
'use strict';
// Own every Chromium context in one process. Only systemd's private Unix socket
// accepts requests. No debugging port, arbitrary script, cookie or filesystem API.
const {randomUUID} = require('node:crypto');
const fs = require('node:fs');
const http = require('node:http');
const path = require('node:path');
const { chromium } = require('playwright-core');

const root = path.join(process.env.HOME, 'profiles');
const profiles = new Map();
const nameOK = s => typeof s === 'string' && /^[a-z][a-z0-9-]{0,31}$/.test(s);
const agentOK = s => typeof s === 'string' && /^[a-f0-9]{16}$/.test(s);
const viewport = {width:1280, height:800};
const home = id => path.join(root, id);
function store(p) {
  const file = path.join(home(p.id), 'profile.json');
  fs.writeFileSync(file+'.tmp', JSON.stringify({id:p.id, created_by:p.created_by, allowed:p.allowed, pending:p.pending}), {mode:0o600});
  fs.renameSync(file+'.tmp', file);
}
fs.mkdirSync(root, {recursive:true, mode:0o700});
for (const id of fs.readdirSync(root)) {
  if (!nameOK(id)) continue;
  const file = path.join(home(id), 'profile.json');
  if (!fs.existsSync(file)) continue;
  const saved = JSON.parse(fs.readFileSync(file,'utf8'));
  if (saved.id !== id || !Array.isArray(saved.allowed) || !saved.allowed.every(agentOK)) throw Error('Invalid profile metadata');
  saved.pending ??= [];
  profiles.set(id, saved);
}

class Refused extends Error {}
function check(ok, message) { if (!ok) throw new Refused(message); }
function webURL(raw) {
  let u;
  try { u = new URL(raw); } catch {}
  check(u && ['http:','https:'].includes(u.protocol) && !u.username && !u.password, 'Enter an HTTP or HTTPS address without credentials.');
  return u;
}
const originOf = page => {
  try { return webURL(page.url()).origin; } catch { return ''; }
};
function pages(p) { return p.ctx ? p.ctx.pages().filter(page => !page.isClosed()) : []; }
function status(p, desktop) {
  const tabs = pages(p);
  const result = {profile:p.id, status:p.ctx?'running':'stopped', created_by:p.created_by,
    controlled_by:p.owner?.actor || null, persistent:true, tabs:tabs.map((page, index) =>
      ({index, origin:originOf(page), active:page===p.page})), desktop_url:'https://remotedev.ws/desk-api/browser#'+p.id};
  if (desktop) Object.assign(result,{allowed:p.allowed,pending:p.pending});
  return result;
}
async function start(p) {
  if (p.ctx) return;
  const ctx = await chromium.launchPersistentContext(path.join(home(p.id),'chromium'), {
    executablePath:path.join(__dirname,'chrome/chrome'), headless:false, chromiumSandbox:true,
    acceptDownloads:false, viewport, permissions:[], serviceWorkers:'block',
    args:['--disable-sync','--disable-background-networking','--disable-notifications','--disable-session-crashed-bubble',
          '--disable-features=Translate,PasswordManagerOnboarding','--no-first-run','--disable-quic']
  });
  ctx.setDefaultTimeout(6000);
  ctx.setDefaultNavigationTimeout(18000);
  await ctx.route('**/*', route => {
    try { webURL(route.request().url()); } catch { return route.abort(); }
    return route.continue();
  });
  p.ctx = ctx;
  ctx.on('close', () => { if (p.ctx === ctx) { p.ctx = p.page = p.owner = null; } });
  ctx.on('page', page => {
    if (ctx.pages().length > 12) { page.close().catch(()=>{}); return; }
    p.page = page;
  });
  p.page = ctx.pages()[0] || await ctx.newPage();
}
function eligible(p, actor) { return actor === 'desktop' || p.allowed.includes(actor); }
const queue = new Map();
function setAccess(p, allowed, pending) {
  check(allowed.length<=32,'A profile can have up to 32 authorized sessions.');
  store({...p,allowed,pending});
  Object.assign(p,{allowed,pending});
  if (p.owner && !eligible(p,p.owner.actor)) p.owner=null;
  return status(p,true);
}
async function operate(req, desktop, streamResponse) {
  const {op,profile:id,client} = req;
  const actor = desktop ? 'desktop' : req.actor;
  check(desktop || agentOK(actor),'This tool needs an AoE session.');
  check(typeof client === 'string' && /^[a-f0-9-]{32,64}$/.test(client),'Invalid client.');
  if (op==='list') return {session:actor, profiles:[...profiles.values()].filter(p=>eligible(p,actor)).map(p=>status(p,desktop))};
  if (op==='disconnect' && !desktop) {
    for (const p of profiles.values()) if (p.owner?.client===client && p.owner.actor===actor) p.owner=null;
    return {};
  }
  check(nameOK(id),'Choose a profile starting with a lowercase letter, then lowercase letters, numbers or hyphens, up to 32 characters.');
  // Serialize actions per profile, including takeovers and permission changes.
  const run = (queue.get(id) || Promise.resolve()).then(async () => {
    let p = profiles.get(id);
    if (op==='create') {
      check(!p,'Name unavailable. Use attach for an existing profile.');
      check(profiles.size < 32, 'Profile limit reached.');
      p = {id, created_by:actor, pending:[], allowed:desktop?[]:[actor]};
      fs.mkdirSync(home(id),{mode:0o700});
      store(p);
      profiles.set(id,p);
    }
    check(p,'Profile unavailable.');
    if (!desktop && op==='request_access') {
      const reason = typeof req.reason==='string' && req.reason.trim();
      check(reason && reason.length<=240,'Give a reason up to 240 characters.');
      const approved=eligible(p,actor);
      if (!approved && !p.pending.some(r=>r.session===actor)) {
        check(p.pending.length<64,'Too many pending requests.');
        const pending=[...p.pending,{id:randomUUID(),session:actor,reason,requested_at:new Date().toISOString()}];
        store({...p,pending});
        p.pending=pending;
      }
      return {profile:id,session:actor,access:approved?'approved':'pending',desktop_url:'https://remotedev.ws/desk-api/browser#'+id};
    }
    check(eligible(p,actor),'Profile unavailable. Use browser_request_access for owner approval.');
    if (desktop && op==='access') {
      check(Array.isArray(req.allowed) && req.allowed.every(agentOK),'Invalid session IDs.');
      check(!('expected' in req) || JSON.stringify(req.expected)===JSON.stringify(p.allowed),
        'Access changed. Reopen Session access and review the new list.');
      const allowed=[...new Set(req.allowed)];
      return setAccess(p,allowed,p.pending.filter(r=>!allowed.includes(r.session)));
    }
    if (desktop && op==='decide') {
      const item=p.pending.find(r=>r.id===req.id);
      check(item && typeof req.approve==='boolean','Request already resolved or no longer valid.');
      return setAccess(p,req.approve?[...p.allowed,item.session]:p.allowed,p.pending.filter(r=>r!==item));
    }
    if(op==='status') return status(p,desktop);
    const mine = p.owner?.client===client && p.owner.actor===actor;
    if (op==='attach' || op==='create') {
      check(desktop || mine || !p.owner || Date.now()-p.owner.last>600000 && p.owner.actor!=='desktop',
        'Profile is in use. Ask the current controller to release it.');
      check(p.ctx || [...profiles.values()].filter(v=>v.ctx || v.starting).length<3, 'Three browsers are running. Stop one first.');
      p.starting=true;
      try { await start(p); } finally { p.starting=false; }
      await p.stream?.stop();
      p.owner={actor,client,last:Date.now()};
      return status(p,desktop);
    }
    check(mine,'Control is held elsewhere. Attach to this profile first.');
    p.owner.last=Date.now();
    if(op==='release'||op==='stop'||op==='tab'||op==='new'||op==='close') await p.stream?.stop();
    if(op==='release') { p.owner=null; return status(p,desktop); }
    if(op==='stop') { await p.ctx.close(); p.ctx=p.page=p.owner=null; return status(p,desktop); }
    if(op==='tab') {
      const tab=pages(p)[req.index];
      check(Number.isInteger(req.index) && tab,'Unknown tab.');
      p.page=tab;
      await tab.bringToFront();
    }
    if (!p.page || p.page.isClosed()) p.page=pages(p).at(-1) || await p.ctx.newPage();
    const page = p.page;
    if (streamResponse) return startStream(p,page,req,streamResponse);
    const size=page.viewportSize();
    if (!desktop && (size.width!==viewport.width || size.height!==viewport.height)) await page.setViewportSize(viewport);
    const bounds=desktop?size:viewport;
    const point = Number.isInteger(req.x) && Number.isInteger(req.y) && req.x>=0 && req.y>=0 && req.x<bounds.width && req.y<bounds.height;
    // The desktop sends CSS pixels. Chromium hit-tests against the scaled
    // surface, but wheel distances remain in CSS pixels.
    const scale=desktop && p.stream?.page===page ? p.stream.scale : 1;
    switch(op) {
      case 'tab': break;
      case 'new': p.page=await p.ctx.newPage(); break;
      case 'close':
        if (pages(p).length===1) await p.ctx.newPage();
        await page.close(); p.page=pages(p).at(-1); break;
      case 'back': await page.goBack({waitUntil:'commit'});break;
      case 'navigate': {
        const url = webURL(req.url);
        await page.goto(url.href,{waitUntil:'domcontentloaded'});break;
      }
      case 'click':
        check(point,'Coordinates must be inside the current page.');
        await page.mouse.click(req.x*scale,req.y*scale);break;
      case 'scroll':
        check(Number.isFinite(req.delta) && Math.abs(req.delta)<=5000,'Invalid scroll distance.');
        if (point) await page.mouse.move(req.x*scale,req.y*scale);
        await page.mouse.wheel(0,req.delta);break;
      case 'fill':
        check(typeof req.selector==='string' && req.selector.length<=512 && typeof req.text==='string','A CSS selector and text are required.');
        const field=page.locator('css='+req.selector);
        check(!await field.evaluate(e=>e.type==='password'||e.type==='file'), 'Enter passwords directly in Browser.');
        await field.fill(req.text);break;
      case 'insert':
        check(desktop && typeof req.text==='string','Only the desktop can type directly.');
        await page.keyboard.insertText(req.text);break;
      case 'press':
        check(typeof req.key==='string' && /^(?:(?:Control|Shift|Alt|Meta)\+){0,3}(?:[a-zA-Z0-9]|Tab|Enter|Escape|Backspace|Delete|Home|End|PageUp|PageDown|Space|Arrow(?:Up|Right|Down|Left))$/.test(req.key),'Unsupported key.');
        await page.keyboard.press(req.key);break;
      case 'read':
        check(originOf(page),'Open a website first.');
        return {origin:originOf(page),text:(await page.locator('body').innerText()).slice(0,20000)};
      case 'screenshot':
        check(originOf(page) || page.url()==='about:blank','Choose an HTTP or HTTPS page.');
        const bytes=await page.screenshot({type:'jpeg',quality:desktop?90:82,timeout:5000});
        return {...status(p,desktop),image:bytes.toString('base64')};
      default:throw new Refused('Unknown browser operation.');
    }
    return status(p,desktop);
  });
  const done=run.catch(()=>{});
  queue.set(id,done);
  try {return await run;} finally {if(queue.get(id)===done)queue.delete(id);}
}

// One authenticated viewer per profile. Frame lengths are uint32 big-endian,
// followed by a JPEG or a JSON status record. Never queue stale frames on a
// slow connection. End periodically so the next request revalidates the login.
async function startStream(p,page,req,res) {
  const {width,height,scale}=req;
  check(Number.isInteger(width) && width>=1 && width<=2560 &&
    Number.isInteger(height) && height>=1 && height<=1600 &&
    Number.isFinite(scale) && scale>=1 && scale<=3,'Invalid viewport.');
  const dpr=Math.min(scale,2560/width,1600/height);
  await p.stream?.stop();
  if (res.destroyed) return;
  await page.bringToFront();
  if (page.viewportSize().width!==width || page.viewportSize().height!==height)
    await page.setViewportSize({width,height});
  const cdp=await p.ctx.newCDPSession(page);
  let next, pulse, expiry, latest, stopping, blocked=false, last=0, ready=false;
  function stop() {
    if (stopping) return stopping;
    clearInterval(pulse); clearTimeout(expiry); clearTimeout(next);
    cdp.off('Page.screencastFrame',frame);
    page.off('close',stop);
    stopping=cdp.detach().catch(()=>{}).finally(()=>{
      if (p.stream?.stop===stop) p.stream=null;
    });
    if (ready) res.end();
    return stopping;
  }
  function current() {
    return !stopping && p.page===page && !page.isClosed() && p.owner?.client===req.client;
  }
  function send(bytes) {
    const len=Buffer.allocUnsafe(4);
    len.writeUInt32BE(bytes.length);
    res.write(len);
    blocked=!res.write(bytes);
  }
  function metadata() {
    if (!current()) return stop();
    if (!blocked) send(Buffer.from(JSON.stringify({width,height,tabs:status(p,true).tabs,allowed:p.allowed})));
  }
  function flush() {
    next=null;
    if (!current()) return stop();
    if (!ready || !latest || blocked) return;
    const delay=last+67-Date.now();
    if (delay>0) { next=setTimeout(flush,delay); return; }
    last=Date.now();
    send(Buffer.from(latest,'base64'));
    latest=null;
  }
  function frame({sessionId,data}) {
    cdp.send('Page.screencastFrameAck',{sessionId}).catch(stop);
    latest=data;
    if (!next) flush();
  }
  p.stream={stop,page,scale:dpr};
  res.once('close',stop);
  res.on('drain',()=>{blocked=false;if(!next)flush();});
  page.once('close',stop);
  cdp.on('Page.screencastFrame',frame);
  try {
    if (res.destroyed) return stop();
    // A CDP viewport clip is anchored to document coordinates. After scrolling
    // it captures empty space above the visible page and misplaces hit targets.
    // Scale the live surface instead so the compositor follows the scroll.
    const surface={width:Math.round(width*dpr),height:Math.round(height*dpr)};
    await cdp.send('Emulation.setDeviceMetricsOverride',{
      width,height,deviceScaleFactor:dpr,mobile:false,scale:dpr
    });
    await cdp.send('Emulation.setVisibleSize',surface);
    // Wait for a compositor frame at the new size before starting capture.
    await cdp.send('Page.captureScreenshot',{format:'jpeg',quality:5,fromSurface:true});
    await cdp.send('Page.startScreencast',{format:'jpeg',quality:90,everyNthFrame:1,
      maxWidth:surface.width,maxHeight:surface.height});
    if (!current()) {res.end();return stop();}
    res.setHeader('Content-Type','application/octet-stream');
    ready=true;
    metadata();flush();
    pulse=setInterval(metadata,1000);
    expiry=setTimeout(stop,25000);
  } catch(e) { await stop(); throw e; }
}

const server = http.createServer(async (req,res)=>{
  res.setHeader('Content-Type','application/json');
  res.setHeader('Cache-Control','no-store');
  try {
    check(req.method==='POST' && ['/desktop','/agent','/stream'].includes(req.url),'Invalid request.');
    let buf='';
    req.setEncoding('utf8');
    for await(const part of req) {buf+=part;check(buf.length<=131072,'Request too large.');}
    const body=JSON.parse(buf);
    if (req.url==='/stream') {
      await operate({...body,op:'stream'},true,res);
      return;
    }
    const result=await operate(body,req.url==='/desktop');
    res.end(JSON.stringify(result));
  } catch(e) {
    // Browser exceptions can contain URLs, selectors or text. Never log or return them.
    if (!(e instanceof Refused)) console.error('Operation failed:',e.name);
    res.end(JSON.stringify({error:e instanceof Refused?e.message:'Browser operation failed. Check the page or retry.'}));
  }
});
server.listen({fd:4});
async function shutdown() {
  server.close();
  await Promise.allSettled([...profiles.values()].map(p=>p.ctx?.close()));
  process.exit(0);
}
process.once('SIGTERM',shutdown);
process.once('SIGINT',shutdown);

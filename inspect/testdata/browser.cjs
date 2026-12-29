// Run from the repository root with Playwright available as a development dependency.
const {chromium}=require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const {spawn}=require('node:child_process');
const {mkdtempSync,rmSync}=require('node:fs');
const {tmpdir}=require('node:os');
const {join}=require('node:path');
const {createInterface}=require('node:readline');
const {once}=require('node:events');
(async()=>{
 const scratch=mkdtempSync(join(tmpdir(),'inspect-browser-'));
 let fixture,browser;
 try{
  const binary=join(scratch,'fixture');
  const build=spawn('go',['build','-o',binary,'./inspect/testdata/browser-fixture'],{stdio:'inherit'});
  const [status]=await once(build,'exit');if(status!==0)throw Error('fixture build failed');
  fixture=spawn(binary,[],{stdio:['ignore','pipe','inherit']});
  const url=await new Promise((resolve,reject)=>{
   const lines=createInterface({input:fixture.stdout});
   lines.on('line',line=>{if(line.startsWith('READY ')){resolve(line.slice(6));lines.close()}});
   fixture.once('exit',()=>reject(Error('fixture exited before readiness')));
  });
  browser=await chromium.launch({headless:true,executablePath:process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE,args:['--no-sandbox']});
  const page=await browser.newPage();
const checks=[];
await page.goto(url + '/inspect/');
await page.waitForSelector('#entries tr');
if(await page.locator('#entries tr').count()!==50)throw Error('Default page size');checks.push('pagination default');
await page.click('#next');await page.waitForFunction(()=>document.querySelectorAll('#entries tr').length>50);checks.push('older pagination');
await page.getByRole('link',{name:'Jobs',exact:true}).click();await page.waitForSelector('#entries tr');
if(!await page.locator('#entries').textContent().then(s=>s.includes('send receipt')))throw Error('category');checks.push('categories');
await page.getByRole('link',{name:'send receipt',exact:true}).click();await page.waitForSelector('#stages li');await page.waitForSelector('#related li');checks.push('details and related timeline');
await page.click('#pause');await page.click('#related-next');await page.waitForFunction(()=>document.querySelectorAll('#related li').length>200);
if(!await page.locator('#related li').first().textContent().then(s=>s.includes('GET /example/0')))throw Error('related pages lost chronological order');checks.push('chronological related pagination');await page.click('#pause');
await page.click('#message-related');await page.waitForSelector('#related li');checks.push('message links');
await page.click('#pause');if(await page.locator('#pause').textContent()!=='Resume refresh')throw Error('pause');await page.click('#pause');checks.push('pause/resume');
await page.getByRole('link',{name:'Diagnostics',exact:true}).click();await page.waitForSelector('.metric');checks.push('diagnostics');
await page.goto(url + '/inspect/?category=requests&search=example%2F61');await page.waitForSelector('#entries tr');if(await page.locator('#entries tr').count()!==1)throw Error('search');checks.push('bookmarkable search');
await page.goto(url + '/inspect/?category=jobs&failures=true');await page.waitForSelector('#entries tr');if(await page.locator('#entries tr').count()!==1)throw Error('failures filter');checks.push('failures filter');
await page.route('**/api/diagnostics',route=>route.fulfill({status:503,body:'Unavailable'}));await page.goto(url + '/inspect/');await page.waitForFunction(()=>!document.querySelector('#warning').hidden&&document.querySelector('#warning').textContent.includes('503'));checks.push('visible connection error');
await page.unroute('**/api/diagnostics');
await page.goto(url + '/inspect/?entry=missing');await page.waitForFunction(()=>document.querySelector('#warning').textContent.includes('pruned'));checks.push('pruned state');
await page.goto(url + '/inspect');await page.waitForSelector('#entries tr');checks.push('bare mount assets');

await page.goto(url + '/inspect/?category=logs');await page.waitForSelector('#entries tr');
if(await page.locator('#entries img').count()!==0 || await page.evaluate(()=>Boolean(window.workbenchInjected)))throw Error('captured markup executed');checks.push('escaped hostile content');
let externalRequests=0;await page.route('https://example.invalid/**',route=>{externalRequests++;return route.abort()});
await page.goto(url + '/inspect/?entry=mail');await page.getByRole('button',{name:'Show sandboxed HTML preview'}).click();await page.waitForSelector('iframe');
if(await page.locator('iframe').getAttribute('sandbox')!=='' || await page.evaluate(()=>Boolean(window.workbenchInjected)) || externalRequests!==0)throw Error('unsafe mail sandbox');checks.push('sandboxed mail preview');

 console.log(JSON.stringify({passed:checks}));
 }finally{
  if(browser)await browser.close();
  if(fixture){fixture.kill('SIGTERM');await once(fixture,'exit')}
  rmSync(scratch,{recursive:true,force:true});
 }
})().catch(e=>{console.error(e);process.exit(1)});

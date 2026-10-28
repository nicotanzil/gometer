'use strict';

// An actual guided import, explicit attachment, save, run and portable bundle.
const assert=require('node:assert/strict');
const fs=require('node:fs');
const os=require('node:os');
const path=require('node:path');
const http=require('node:http');
const {spawn}=require('node:child_process');
const {chromium}=require(process.env.PLAYWRIGHT_MODULE||'playwright');
const repo=path.resolve(__dirname,'../../..');

async function main(){
  const workspace=fs.mkdtempSync(path.join(os.tmpdir(),'gometer-jmx-browser-'));
  let dashboard,browser,authCalls=0,workCalls=0,active=0,peak=0;
  const errors=[],rows=new Map(),runtimeToken='runtime-only-browser-token';
  const auth=http.createServer(async(req,res)=>{
    authCalls++;let body='';for await(const part of req)body+=part;
    assert.equal(body,'grant_type=client_credentials');assert.equal(req.headers.authorization,'Basic ZGVtbzpkZW1v');
    res.setHeader('Content-Type','application/json');setTimeout(()=>res.end(JSON.stringify({access_token:runtimeToken})),150);
  });
  const app=http.createServer((req,res)=>{
    workCalls++;active++;peak=Math.max(peak,active);
    assert.equal(req.headers.authorization,'Bearer '+runtimeToken);
    assert.equal(req.headers.host,'application.fixture.test:'+app.address().port);
    const value=req.headers['x-fixture-value'];assert.ok(['alpha','beta','gamma'].includes(value));rows.set(value,(rows.get(value)||0)+1);
    res.on('finish',()=>active--);
    setTimeout(()=>res.end('ok'),process.env.GOMETER_JMX_LONG==='1'?30:3);
  });
  try{
    await Promise.all([new Promise(resolve=>auth.listen(0,'127.0.0.1',resolve)),new Promise(resolve=>app.listen(0,'127.0.0.1',resolve))]);
    dashboard=spawn(process.env.GOMETER_BINARY||path.join(repo,'bin/gometer'),['ui','-listen','127.0.0.1:0','-data',workspace],{stdio:['ignore','pipe','pipe']});
    let stderr='';dashboard.stderr.on('data',chunk=>{stderr+=chunk;});
    const url=await new Promise((resolve,reject)=>{let output='';const timer=setTimeout(()=>reject(new Error('Dashboard startup: '+stderr)),15000);dashboard.stdout.on('data',chunk=>{output+=chunk;const m=output.match(/http:\/\/127\.0\.0\.1:\d+/);if(m){clearTimeout(timer);resolve(m[0]);}});dashboard.once('exit',code=>{clearTimeout(timer);reject(new Error(`Dashboard exited ${code}: ${stderr}`));});});
    browser=await chromium.launch({headless:true,...(process.env.CHROME_PATH?{executablePath:process.env.CHROME_PATH}:{})});
    const page=await browser.newPage({viewport:{width:1440,height:1100}});
    page.setDefaultTimeout(10000);
    page.on('pageerror',e=>errors.push(e.message));
    page.on('response',r=>{if(r.status()>=500)errors.push(`${r.status()} ${new URL(r.url()).pathname}`);});
    await page.goto(url);await page.waitForFunction(()=>document.querySelector('#config-json').value.includes('"url"'));
    const api=(route,method='GET',body)=>page.evaluate(async({route,method,body})=>{
      const response=await fetch(route,{method,headers:{'Content-Type':'application/json','X-Gometer-Token':document.querySelector('meta[name="gometer-token"]').content},...(body===undefined?{}:{body:JSON.stringify(body)})});
      return {status:response.status,body:await response.json()};
    },{route,method,body});
    await page.locator('#test-resume').click();
    await page.locator('#builder-settings-tab').click();
    await page.locator('#import-jmx').click();
    await page.locator('[data-jmx-file]').setInputFiles(path.join(repo,'examples/jmx/authenticated-csv.jmx'));
    await page.locator('.jmx-attachments').waitFor();
    assert.equal(authCalls+workCalls,0,'Choosing and analyzing a JMX must not send target traffic.');
    await page.locator('[data-jmx-csv]').setInputFiles({name:'bom.csv',mimeType:'text/csv',buffer:Buffer.from('\ufeffalpha\n')});
    await page.locator('[data-jmx-csv-encoding]').selectOption('UTF-8');
    await page.locator('.jmx-detail').filter({hasText:'byte-order marks'}).waitFor();
    await page.locator('[data-jmx-csv]').setInputFiles(path.join(repo,'examples/jmx/headerless.csv'));
    await page.getByText('Attached: headerless.csv',{exact:true}).waitFor();
    await page.locator('[data-jmx-property="auth_port"]').fill(String(auth.address().port));
    await page.locator('[data-jmx-property="app_port"]').fill(String(app.address().port));
    await page.locator('[data-jmx-property="users"]').fill('3');
    await page.locator('[data-jmx-property="iterations"]').fill('2');
    await page.locator('[data-jmx-property="duration"]').fill('30');
    await page.getByRole('button',{name:'Apply values',exact:true}).click();
    await page.locator('.jmx-components [data-jmx-component="runtime"]').click();
    await page.locator('[data-jmx-runtime]').check();
    for(const theme of ['light','dark','system']){await page.locator('#theme-select').selectOption(theme);for(const width of [1440,768,390,320]){await page.setViewportSize({width,height:1100});assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),true,`JMX review overflow ${width}px ${theme}`);}}
    await page.setViewportSize({width:1440,height:1100});await page.locator('#theme-select').selectOption('light');
    await page.getByRole('button',{name:'Preview journey',exact:true}).click();
    await page.getByRole('heading',{name:'Setup, then workload',exact:true}).waitFor();
    await page.getByRole('button',{name:'Continue to save',exact:true}).click();
    await page.getByRole('button',{name:'Save scenario',exact:true}).click();
    await page.getByRole('button',{name:'Open in journey builder',exact:true}).waitFor();
    assert.equal(authCalls+workCalls,0,'Runtime review and saving must not start the workload.');
    await page.getByRole('button',{name:'Open in journey builder',exact:true}).click();
    await page.waitForFunction(()=>JSON.parse(document.querySelector('#config-json').value).setup);
    const savedConfig=JSON.parse(await page.locator('#config-json').inputValue());
    assert.ok(savedConfig.setup);assert.equal(savedConfig.vus,3);assert.equal(savedConfig.iterations,2);
    await page.locator('#builder-settings-tab').click();
    await page.locator('#start').click();
    await page.waitForFunction(()=>document.querySelector('#run-status').textContent==='PASSED',null,{timeout:20000});
    assert.equal(authCalls,1);assert.equal(workCalls,6);assert.deepEqual(Object.fromEntries(rows),{alpha:2,beta:2,gamma:2});
    const completed=await page.evaluate(()=>({id:current.id,result:current.result}));
    assert.equal(completed.result.completed,6);assert.equal(completed.result.setup.requests.completed,1);assert.equal(completed.result.schema_version,12);
    assert.match(await page.locator('#run-setup-summary').innerText(),/excluded from workload metrics/);
    await page.evaluate(()=>new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve))));
    await page.locator('#phase-chart').focus();await page.locator('#phase-chart').press('Home');
    assert.match(await page.locator('#phase-chart-reading').textContent(),/Configured users: 0/,'User admission must not be drawn during setup.');
    assert.equal((await page.content()).includes(runtimeToken),false,'Runtime token appeared in the page.');
    const bundle=await api('/api/runs/'+completed.id);assert.equal(bundle.status,200);assert.equal(JSON.stringify(bundle.body).includes(runtimeToken),false);
    const html=await page.evaluate(async id=>{
      const response=await fetch('/api/runs/'+id+'/report.html',{headers:{'X-Gometer-Token':document.querySelector('meta[name="gometer-token"]').content}});
      return {status:response.status,text:await response.text()};
    },completed.id);
    assert.equal(html.status,200);assert.match(html.text,/Run setup/);assert.match(html.text,/excluded from workload metrics/);assert.equal(html.text.includes(runtimeToken),false);
    const imported=await api('/api/runs/import','POST',bundle.body);assert.equal(imported.status,201);
    assert.equal(authCalls,1);assert.equal(workCalls,6);
    // Reopening migration source must retain the explicit CSV attachment.
    const library=await api('/api/state');
    const record=await api('/api/scenarios/'+library.body.scenarios[0].id);
    assert.equal(Object.values(record.body.migration.attachments)[0].content,'alpha\nbeta\ngamma\n');
    const source=fs.readFileSync(path.join(repo,'examples/jmx/authenticated-csv.jmx'),'utf8');
    const unrecognized=source.replace('${__setProperty(accessToken, ${token})}','log.info("not an export")');
    const blocked=await api('/api/jmx/analyze','POST',{source:unrecognized,filename:'script.jmx',accept_runtime:true});
    assert.equal(blocked.status,200);assert.ok(blocked.body.blockers>0);assert.equal(blocked.body.config,undefined);
    if(process.env.GOMETER_JMX_SOURCE){
      const checked=await api('/api/jmx/analyze','POST',{source:fs.readFileSync(process.env.GOMETER_JMX_SOURCE,'utf8'),filename:'supplied-plan.jmx',accept_runtime:true});
      assert.equal(checked.status,200);assert.equal(checked.body.blockers,0);assert.equal(checked.body.missing_inputs,1);assert.equal(checked.body.config,undefined);
      assert.equal(authCalls,1);assert.equal(workCalls,6);
      console.log('Supplied JMX recheck: zero compatibility blockers; explicit CSV attachment and encoding still required. No target traffic.');
    }
    for(const theme of ['light','dark','system']){await page.locator('#theme-select').selectOption(theme);for(const width of [1440,768,390,320]){await page.setViewportSize({width,height:1100});assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),true,`Setup results overflow ${width}px ${theme}`);}}
    await page.setViewportSize({width:1440,height:1100});await page.locator('#theme-select').selectOption('light');
    if(process.env.GOMETER_JMX_SCREENSHOT){await page.evaluate(()=>scrollTo(0,0));await page.screenshot({path:process.env.GOMETER_JMX_SCREENSHOT,fullPage:true});}
    if(process.env.GOMETER_JMX_LONG==='1'){
      const config={...savedConfig,vus:15,iterations:0,duration:'300s'};peak=0;
      const before=workCalls,setupBefore=authCalls;
      const launched=await api('/api/runs','POST',config);assert.equal(launched.status,202);
      let run;
      for(let i=0;i<330;i++){await new Promise(resolve=>setTimeout(resolve,1000));run=(await api('/api/runs/'+launched.body.id)).body;if(!['running','stopping'].includes(run.status))break;}
      assert.equal(run.status,'passed');assert.equal(run.result.load_seconds,300);assert.equal(authCalls-setupBefore,1);assert.equal(run.result.completed,workCalls-before);assert.equal(run.result.completed,run.result.journeys.completed);assert.ok(peak<=15&&peak>=2);assert.equal(run.result.setup.requests.completed,1);
      const report={users:15,load_seconds:run.result.load_seconds,total_seconds:run.result.total_seconds,setup_requests:authCalls-setupBefore,workload_requests:workCalls-before,reported_completed:run.result.completed,peak_fixture_requests:peak,setup_seconds:run.result.setup.seconds,status:run.status,schema:run.result.schema_version};
      if(process.env.GOMETER_JMX_LONG_REPORT)fs.writeFileSync(process.env.GOMETER_JMX_LONG_REPORT,JSON.stringify(report,null,2)+'\n');
      console.log(JSON.stringify(report));
    }
    assert.deepEqual(errors,[]);
    console.log('JMX browser passed: explicit CSV/UTF-8 review, no-traffic import/save, one setup + six workload requests, private runtime exports, schema12 bundle, retained attachments, script rejection and responsive themes.');
  }finally{
    if(browser)await browser.close();
    if(dashboard&&dashboard.exitCode===null){dashboard.kill('SIGTERM');await new Promise(resolve=>dashboard.once('exit',resolve));}
    await Promise.all([new Promise(resolve=>auth.close(resolve)),new Promise(resolve=>app.close(resolve))]);
    fs.rmSync(workspace,{recursive:true,force:true});
  }
}
main().catch(error=>{console.error(error);process.exitCode=1;});

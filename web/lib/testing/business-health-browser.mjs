// Local Next on 49312 with DOOPS_CONSOLE_ALLOWED_GATEWAYS=http://127.0.0.1:49311.
// node lib/testing/business-health-browser.mjs [playwright-core module] [screenshot directory]
import assert from "node:assert/strict"
import { createServer } from "node:http"
import { mkdir } from "node:fs/promises"
import { WebSocketServer } from "ws"
import { buildDefaultPluginState } from "../plugins/resolver.ts"
import { resolveCoreTargetInspectionSkillMap } from "../plugins/types.ts"

const { chromium } = await import(process.argv[2] || "playwright-core")
const out = process.argv[3] || "outputs/business-health"
await mkdir(out, {recursive:true})
const web = "http://127.0.0.1:49312"
const gateway = "http://127.0.0.1:49311"
const targets = ["kubernetes", "linux"].map((mode, i) => ({
  cluster:"campus", instance:"node"+i, key:"campus/node"+i, status:"online", mode, kubernetes_available:!i,
}))
let scenario = "success"
const now = Date.now()
const skill = resolveCoreTargetInspectionSkillMap().apps
const domain = "courses.example.test"
const deployment = i => ({cluster:"campus",instance:"node"+i,namespace:"teaching",application:"courses",database:"catalog",verified_at:"2026-01-01T01:00:00Z"})
const site = (path,name) => ({name,domain,path,scheme:"https",cluster:"campus",instance:"node0",environment:"仅内网"})
const systems = [
  {asset_id:"courses",name:"教学选课",owner:"教务处",active:true,revision:1,deployments:[deployment(0),deployment(1)],websites:[site("/","电脑入口"),site("/mobile","移动选课"),{...site("/mobile","同址异机"), instance:"node1"}]},
  {asset_id:"library",name:"馆藏检索",owner:"图书馆",active:true,revision:1,deployments:[],websites:[site("/books","图书检索")]},
  {asset_id:"new",name:"迎新平台",owner:"学工部",active:true,revision:1,deployments:[],websites:[site("/welcome","迎新入口")]},
]
const errors = [], calls = []
const report = n => {
  const at = now-60000*n
  const run = {id:"run-0"+n,status:n===1?"critical":"pass",started_at_ms:at-1000,finished_at_ms:at,
    schedule_name:"站点可用性",skills:[skill],total_targets:n===1?1:2,total_assets:3,passed_checks:1,warning_checks:0,failed_checks:n===1?1:0}
  const sample = (path,status,status_code) => ({url:"https://"+domain+path,status,status_code,latency_ms:72,error:status==="critical"?"移动入口加载失败":""})
  return {run,items:[{id:n,cluster:"campus",instance:"node0",asset_kind:"app",asset_id:"courses",status:run.status,
    strategy:skill,finished_at_ms:at,checks:[],artifact_json:{endpoints:n===1?[sample("/mobile","critical",500),sample("/books",undefined,200)]:[sample("/","pass",200),sample("/welcome","pass",200)]}},
    ...(n===2?[{id:3,cluster:"campus",instance:"node1",asset_kind:"app",asset_id:"courses",status:"pass",
      strategy:skill,finished_at_ms:at,checks:[],artifact_json:{endpoints:[sample("/mobile","pass",200)]}}]:[])]}
}
const server = createServer((req,res)=>{
  const send=(obj,code=200)=>{res.writeHead(code,{"Content-Type":"application/json"});res.end(JSON.stringify(obj))}
  const url = new URL(req.url,gateway)
  if(url.pathname==="/v1/auth/login")return send({token:"local-browser-synthetic"})
  if(req.headers.authorization!=="Bearer local-browser-synthetic")return send({},401)
  switch(url.pathname){
    case "/v1/auth/me":return send({user_id:"test",username:"tester",is_admin:true,token_id:"browser",issued_at:new Date(now).toISOString()})
    case "/v1/targets":return send({targets:scenario==="offline"?targets.slice(0,1):targets})
    case "/v1/assets/target-manifest":return send({manifest:{revision:1,resources:[]}})
    case "/v1/assets/workspace":return send({targets})
    case "/v1/admin/instances":return send({instances:targets})
    case "/v1/assets/catalog":return send({records:[]})
    case "/v1/assets/clusters":return send({clusters:[]})
    case "/v1/assets/machines":return send({machines:[]})
    case "/v1/assets/systems":
      if(scenario==="invalid-list")return send({systems:null})
      if(scenario==="no-systems")return send({systems:[]})
      if(scenario==="no-websites")return send({systems:[{...systems[0],asset_id:"scheduler",name:"排课后台任务",websites:[]}]})
      return send({systems})
    case "/v1/assets/dashboard":return send({machines:0,systems:3,websites:5,clusters:[],unassigned:[]})
    case "/v1/assets/topology":return send({runtime:[{cluster:"campus",instance:"node0",namespace:"teaching",status:"online",
      bindings:scenario==="unbound"?[]:[{application:"courses",uid:"workload-a"}],workloads:[{kind:"Deployment",name:"course-api",uid:"workload-a"}]}]})
    case "/v1/skills":return send({skills:[]})
    case "/v1/plugins":return send(buildDefaultPluginState({isAdmin:true,configured:true}))
    case "/v1/monitor/runs/run-01":return send(report(1))
    case "/v1/monitor/runs/run-02":return send(report(2))
    case "/v1/monitor/overview":return send({scope:"global",range:"24h",from_ms:now-86400000,to_ms:now,
      summary:{avg_memory_percent:24,avg_cpu_percent:13,avg_disk_percent:35,max_disk_percent:40,online_agents:2,offline_agents:0,total_runs:2,total_assets:3,covered_assets:3,critical_assets:1},
      recent_runs:[report(1).run,report(2).run],by_kind:{},resources:[],top_cpu:[],top_memory:[],top_disk:[],threshold_alerts:[],trends:[]})
    case "/v1/monitor/alert-governance":return send({silences:[],acknowledgements:[],acks:[]})
    case "/v1/audit":return send({events:["course-api-other","course-api"].map((r,i)=>({
      id:905-i, cluster:"campus",instance:"node0",action:"exec",username:i?"值班甲":"无关人员",status:"success",
      command_summary:"doops_k8s rollout-restart namespace=teaching resource=deployment/"+r,ended_at:new Date(now).toISOString()
    }))})
    default:errors.push(req.method+" "+url.pathname);return send({},404)
  }
})
const digest = "sha256:"+"a".repeat(64)
const ws = new WebSocketServer({server,path:"/v1/rpc"})
ws.on("connection",(socket,req)=>{
  const target = new URL(req.url,gateway).searchParams.get("instance")
  if(req.headers.authorization!=="Bearer local-browser-synthetic")return socket.close()
  socket.on("message",raw=>{
    const m=JSON.parse(String(raw))
    const send=body=>socket.send(JSON.stringify({jsonrpc:"2.0",...body}))
    if(m.method==="initialize")return send({id:m.id,result:{capabilities:{}}})
    const a=m.params.arguments
    let output
    const kube=m.params.name==="doops_k8s"
    calls.push(a)
    if(kube && target==="node0" && a.operation==="get" && a.namespace==="teaching" && a.output.startsWith("jsonpath=")){
      assert.doesNotMatch(a.output,/\.env|secret|\.data\b/i)
      if(a.kind==="deployments"&&a.name==="course-api")output="workload-a\t7\t7\t2\t2\t2\tapi=reg.test/courses:2.4.1;"
      if(a.kind==="replicasets")output="other-rs\tunrelated\nrs-a\tworkload-a"
      if(a.kind==="pods")output=["other-rs","rs-a","rs-a"].map((rs,i)=>{
        const tag=i===0||i===2&&scenario==="mixed"?"other":"2.4.1"
        return "pod-"+i+"\t"+rs+"\t\tRunning\tTrue\tapi=reg.test/courses:"+tag+"="+digest+"=true=2026-01-01T00:00:00Z;"
      }).join("\n")
    }else if(m.params.name==="doops_shell"&&target==="node1"){
      assert.match(a.command,/container ls .*label=com.docker.compose.project=teaching.*label=com.docker.compose.service=courses/)
      assert.doesNotMatch(a.command,/Config\.Env|restart|delete|stop|exec /)
      output="/courses-1\tteaching\tcourses\trunning\treg.test/courses:2.4.1\t"+digest+"\t2026-01-01T00:00:00Z\thealthy"
    }
    if(!output){errors.push("unexpected tool "+m.params.name);return send({id:m.id,error:{code:-1,message:"unsupported"}})}
    send({method:"notifications/message",params:{sessionID:a.session_id,request_id:m.id,data:"version-begin\n"+output+"\nversion-end\n"}})
    send({id:m.id,result:{content:[{type:"text",text:kube?"Kubernetes operation complete.":"Operation complete."}]}})
  })
})
await new Promise(resolve=>server.listen(49311,"127.0.0.1",resolve))
const b=await chromium.launch({channel:"chrome"})
const p=await b.newPage({viewport:{width:1440,height:900}})
p.setDefaultTimeout(8000)
p.on("pageerror",e=>errors.push(e.message))
p.on("console",m=>{if(["error","warning"].includes(m.type()))errors.push(m.text().slice(0,200))})
p.on("response",r=>{if(r.status()>=400)errors.push([r.status(),new URL(r.url()).pathname])})
p.on("requestfailed",r=>{if(r.failure()?.errorText!=="net::ERR_ABORTED")errors.push(r.failure()?.errorText)})
const btn=(name,scope=p)=>scope.getByRole("button",{name,exact:true})
const see=txt=>p.getByText(txt,{exact:false}).first().waitFor()
const shot=async name=>{
  assert.ok(await p.evaluate(()=>document.documentElement.scrollWidth<=innerWidth))
  await p.screenshot({path:out+"/"+name+".png",animations:"disabled"})
}
const filter=async name=>{
  await p.getByRole("combobox",{name:"按健康状态筛选"}).click()
  await p.getByRole("option",{name}).click()
  await p.getByRole("listbox").waitFor({state:"hidden"})
  await btn("详情").first().waitFor()
}
try {
  await p.addInitScript(()=>localStorage.setItem("doops.onboarded","1"))
  await p.goto(web+"/console")
  await p.getByLabel("服务地址").fill(gateway)
  await p.getByLabel("用户名").fill("tester")
  await p.getByLabel("密码",{exact:true}).fill("synthetic-browser-password")
  await btn("登录").click()
  await p.locator("#login-gateway").waitFor({state:"hidden"})
  await p.waitForLoadState("networkidle")
  await p.getByText("业务系统",{exact:true}).first().click()
  await see("异常 · HTTP 500")
  await filter(/全部异常/)
  assert.equal(await btn("详情").count(),1)
  await see("教学选课");await shot("01-secondary-failure")
  await filter(/全部在用入口通过/);await see("迎新平台");assert.equal(await btn("详情").count(),1)
  await filter(/待探活/);await see("馆藏检索");assert.equal(await btn("详情").count(),1)
  await shot("02-missing")
  console.log("PASS 电脑端通过、次入口失败、缺状态待核实、跨报告按入口聚合")
  await p.getByText("Agent 概览",{exact:true}).first().click()
  await btn("关联业务与版本").click()
  await see("部署目标 · campus/node0")
  await see("教学选课")
  assert.equal(await btn("详情").count(),1)
  await shot("03-target")
  await btn("查看全部目标").click()
  assert.equal(await btn("详情").count(),3)
  await p.getByText("业务态势",{exact:true}).first().click()
  await btn("定位业务").first().waitFor();await shot("03-situation")
  await btn("定位业务").first().click()
  await see("当前入口");await see("关系登记时间")
  const dialog=p.getByRole("dialog")
  await btn("原始报告",dialog).first().waitFor()
  const row=dialog.getByRole("row").filter({hasText:"当前入口"})
  assert.match(await row.innerText(),/campus\/node0/)
  assert.match(await row.innerText(),/异常 · HTTP 500/)
  assert.match(await dialog.getByRole("row").filter({hasText:"同址异机"}).innerText(),/通过 · HTTP 200/)
  assert.equal(await p.getByText("馆藏检索",{exact:true}).count(),1)
  await shot("03-same-url")
  await see("实际运行版本")
  const read=btn("核验运行版本",dialog)
  assert.equal(await read.nth(1).isDisabled(),true)
  await read.first().click()
  await see("同名资源操作 #904")
  assert.equal(await dialog.getByText(/无关人员|courses:other/).count(),0)
  await see("运行实例（2）")
  await see("运行镜像一致")
  await dialog.getByText("运行实例（2）").click()
  await see("pod-1 · 就绪")
  await see("pod-2 · 就绪")
  await dialog.getByText("pod-2 · 就绪").scrollIntoViewIfNeeded()
  await shot("04-deployment")
  await p.getByText(/本次按 Compose 项目/).click()
  await read.click()
  await see("Compose · teaching / courses")
  assert.equal(await dialog.getByText("运行镜像一致",{exact:true}).count(),2)
  await dialog.getByText(/容器启动时间仅供对照/).scrollIntoViewIfNeeded()
  await shot("05-compose")
  console.log("PASS 业务态势定位、精确绑定、过滤同名审计和其他 Pod，Compose 确认后读回")
  scenario="mixed"
  await btn("重新核验",dialog).first().click()
  await see("reg.test/courses:other")
  assert.equal(await dialog.getByText("运行镜像一致",{exact:true}).count(),1)
  await see("pod-2 的 api 与配置镜像不符")
  await dialog.getByText("pod-2 的 api 与配置镜像不符").scrollIntoViewIfNeeded()
  await shot("06-mixed")
  scenario="offline"
  await dialog.getByText(/目标离线 · 历史快照/).waitFor({timeout:16000})
  await see("上次运行镜像 · reg.test/courses:2.4.1")
  assert.ok(await btn("核验运行版本",dialog).isDisabled())
  assert.equal(await dialog.getByText("运行镜像一致",{exact:true}).count(),0)
  await dialog.getByText(/上次运行镜像/).scrollIntoViewIfNeeded()
  await shot("06-offline")
  console.log("PASS 从 Agent 按部署定位、返回筛选、离线保留带时间的历史快照")
  scenario="unbound";const before=calls.length
  await btn("重新核验",dialog).first().click()
  await see("未找到唯一");assert.equal(calls.length,before)
  await p.setViewportSize({width:390,height:844})
  await p.getByText("未找到唯一",{exact:false}).first().scrollIntoViewIfNeeded()
  await shot("07-mobile")
  await row.scrollIntoViewIfNeeded()
  assert.ok(await row.evaluate(el=>el.scrollWidth<=el.clientWidth))
  await shot("08-mobile-entry")
  await p.keyboard.press("Escape")
  await dialog.waitFor({state:"hidden"})
  await p.setViewportSize({width:1440,height:900})
  await p.getByRole("button",{name:/重置筛选/}).click()
  scenario="invalid-list"
  await btn("刷新").click()
  await see("Gateway 返回的系统列表无效")
  assert.equal(await btn("详情").count(),0)
  await shot("09-invalid")
  scenario="no-systems"
  await btn("重新读取").click()
  await see("尚未登记业务系统")
  assert.equal(await btn("详情").count(),0)
  await shot("10-empty")
  scenario="no-websites"
  await btn("刷新").click()
  await see("排课后台任务")
  await btn("详情").click()
  await see("尚未登记关联网站入口")
  await see("实际运行版本与数据库依赖")
  assert.equal(await dialog.getByText(/上次运行镜像|历史快照|找不到选定入口/).count(),0)
  assert.equal(await p.getByText(/未找到对应业务系统/).count(),0)
  await shot("11-no-website")
  assert.equal(calls.length,before)
  console.log("PASS 无效返回明确报错，重试空台账，无网站后台任务仍可查看版本且不会自动发命令")
  assert.deepEqual(errors,[])
  console.log("PASS 版本混跑、UID 未绑定不调用、移动端、控制台与网络")
} catch(err){
  console.log("ISSUES",errors)
  await shot("failed")
  console.log((await p.locator("body").innerText()).slice(-900))
  throw err
} finally {
  await b.close();ws.close();server.close()
}

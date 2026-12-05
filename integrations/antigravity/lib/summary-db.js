import{statSync}from"node:fs";import{DatabaseSync}from"node:sqlite";const BASE_COLS=["conversation_id","status","not_fully_idle","killed","step_count","title","workspace_uris","last_modified_time"],OPT_COLS=["parent_conversation_id","nesting_depth","agent_name"];export function isAgentIntroducedHead(steps){if(!Array.isArray(steps))return!1;for(const step of steps){if(!step||typeof step!="object")continue;const t=String(step.type||"").trim().toUpperCase(),s=String(step.source||"").trim().toUpperCase();if(!t&&!s)continue;return t==="SYSTEM_MESSAGE"||t==="CORTEX_STEP_TYPE_SYSTEM_MESSAGE"||t==="USER_INPUT"&&!!s&&s!=="USER_EXPLICIT"&&s!=="SYSTEM"}return!1}

const SUBAGENT_UUID_RE=/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const SUBAGENT_META_LINE_RE=/^(?:Teamwork state folder:|Relay to:|Parameters:|Content of \S+:)/i;

function clipSubagentLine(text,max=60){
  const line=String(text||"").replace(/\s+/g," ").trim();
  if(!line)return"";
  const chars=[...line];
  return chars.length>max?chars.slice(0,max).join("").trimEnd()+"\u2026":chars.join("");
}

function firstMeaningfulLine(text){
  for(const raw of String(text||"").split(/\r?\n/)){
    const line=raw.trim();
    if(!line||line==="---"||SUBAGENT_META_LINE_RE.test(line))continue;
    return clipSubagentLine(line,60);
  }
  return"";
}

export function subagentHeadMeta(steps){
  if(!Array.isArray(steps))return{parentId:"",prompt:""};
  for(const step of steps){
    if(!step||typeof step!="object")continue;
    const t=String(step.type||"").trim().toUpperCase();
    const s=String(step.source||"").trim().toUpperCase();
    if(!t&&!s)continue;
    if(t==="USER_INPUT"&&(!s||s==="USER_EXPLICIT"))return{parentId:"",prompt:""};
    if(t==="SYSTEM_MESSAGE"||t==="CORTEX_STEP_TYPE_SYSTEM_MESSAGE"){
      let raw=String(step.content||""),a;
      while((a=raw.indexOf("<SYSTEM_MESSAGE>"))>=0){
        const after=raw.slice(a+16),trimmed=after.trim();
        if(trimmed.startsWith("[Message]")){
          const b=trimmed.indexOf("</SYSTEM_MESSAGE>");
          const body=(b>=0?trimmed.slice(0,b):trimmed).trim();
          const ci=body.indexOf(" content=");
          const hdr=ci>=0?body.slice(0,ci):body.split("\n",1)[0];
          const content=ci>=0?body.slice(ci+9).trim():"";
          let parentId="";
          for(const tok of hdr.split(/\s+/)){
            if(tok.startsWith("sender=")){
              const id=tok.slice(7).split("/",1)[0];
              if(SUBAGENT_UUID_RE.test(id))parentId=id.toLowerCase();
            }
          }
          return{parentId,prompt:firstMeaningfulLine(content)};
        }
        raw=after;
      }
      return{parentId:"",prompt:""};
    }
    if(t==="USER_INPUT"&&s&&s!=="USER_EXPLICIT"&&s!=="SYSTEM"){
      return{parentId:"",prompt:firstMeaningfulLine(step.content)};
    }
    return{parentId:"",prompt:""};
  }
  return{parentId:"",prompt:""};
}

export function subagentFallbackTitle({rawId,native,states,convs,sessionTitles,headMeta}){
  const seen=new Set(rawId?[String(rawId).toLowerCase()]:[]);
  let cur=String(native?.parent_conversation_id||headMeta?.parentId||"").trim().toLowerCase();
  let ancestorTitle="";
  for(let hop=0;hop<6&&cur&&!seen.has(cur);hop++){
    seen.add(cur);
    const ancState=states?.get(cur);
    const ancTitle=String(sessionTitles?.get(cur)||ancState?.title||convs?.[cur]?.summary?.Title||"").trim();
    if(ancTitle){ancestorTitle=ancTitle;break}
    cur=String(ancState?.parent_conversation_id||"").trim().toLowerCase();
  }
  const agentName=String(native?.agent_name||"").trim();
  const prompt=String(headMeta?.prompt||"").trim();
  if(agentName&&ancestorTitle)return`${agentName} \u00b7 ${ancestorTitle}`;
  if(agentName&&prompt)return`${agentName} \u00b7 ${prompt}`;
  if(agentName)return agentName;
  if(prompt)return prompt;
  return ancestorTitle;
}export function summaryFileSignature(target){try{const s=statSync(target,{bigint:!0});return`${s.dev}:${s.ino}:${s.size}:${s.mtimeNs}`}catch{return"-"}}export function summaryStamp(dbPath){return`${summaryFileSignature(dbPath)}|wal:${summaryFileSignature(dbPath+"-wal")}`}function shapedRow(row){let workspaceUris=[];try{const parsed=JSON.parse(row.workspace_uris);Array.isArray(parsed)&&(workspaceUris=parsed.filter(uri=>typeof uri=="string"&&uri))}catch{}return{...row,WorkspaceURIs:workspaceUris}}export function createSummaryStateStore(dbPath){const stats={opens:0,closes:0,fullScans:0,pointLookups:0,cacheHits:0,reopens:0,probes:0};let db,identity,allStmt,oneStmt,probeStmt,snapshot,snapshotStamp;function fileIdentity(){try{const s=statSync(dbPath,{bigint:!0});return{id:`${s.dev}:${s.ino}`,exists:!0}}catch{return{id:"",exists:!1}}}function closeConnection(){db&&(function(){try{db.close()}catch{}}(),stats.closes++),db=void 0,allStmt=void 0,oneStmt=void 0,probeStmt=void 0,identity=void 0}function connection(){const{id,exists}=fileIdentity();if(!exists){closeConnection();return}if(db&&identity===id)return db;db&&(closeConnection(),stats.reopens++);const opened=new DatabaseSync(dbPath,{readOnly:!0});try{opened.exec("PRAGMA query_only = 1; PRAGMA busy_timeout = 50");const have=new Set(opened.prepare("PRAGMA table_info(conversation_summaries)").all().map(r=>r.name)),cols=BASE_COLS.concat(OPT_COLS.filter(c=>have.has(c))),allSql="SELECT "+cols.join(", ")+" FROM conversation_summaries",nextAll=opened.prepare(allSql),nextOne=opened.prepare(allSql+" WHERE conversation_id = ?"),nextProbe=opened.prepare("SELECT 1 FROM conversation_summaries LIMIT 1");return db=opened,identity=id,allStmt=nextAll,oneStmt=nextOne,probeStmt=nextProbe,stats.opens++,db}catch(error){try{opened.close()}catch{}throw error}}function states(){const stamp=summaryStamp(dbPath);if(snapshot&&stamp===snapshotStamp)return stats.cacheHits++,snapshot;try{const conn=connection();if(!conn)return snapshot=new Map,snapshotStamp=stamp,snapshot;const map=new Map(allStmt.all().map(row=>[row.conversation_id,shapedRow(row)]));return stats.fullScans++,snapshot=map,snapshotStamp=stamp,map}catch(error){snapshot=void 0,snapshotStamp=void 0,closeConnection();throw error}}function cachedStates(){if(snapshot&&summaryStamp(dbPath)===snapshotStamp)return snapshot}function probe(){try{const conn=connection();conn&&(probeStmt.get(),stats.probes++)}catch(error){closeConnection();throw error}}function checkedStates(){const map=states();return probe(),map}function get(rawId){const fresh=cachedStates();return fresh?fresh.get(rawId):point(rawId)}function point(rawId){try{const conn=connection();if(!conn)return;const row=oneStmt.get(rawId);return stats.pointLookups++,row?shapedRow(row):void 0}catch(error){closeConnection();throw error}}function close(){closeConnection(),snapshot=void 0,snapshotStamp=void 0}return{states,checkedStates,cachedStates,get,point,probe,close,stamp:()=>summaryStamp(dbPath),stats,get connected(){return db!==void 0}}}

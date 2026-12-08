import{execFile}from"node:child_process";import{createHash}from"node:crypto";import{existsSync}from"node:fs";import{readFile}from"node:fs/promises";import{homedir}from"node:os";import{join}from"node:path";const KEYCHAIN_DATE=/^\s*"(cdat|mdat)"<timedate>=.*?"([0-9]{14}Z)/,KEYRING_PREFIX="go-keyring-base64:";
// A sign-in stamp has to change when the account changes, and only then. agy rewrites its stored token at every
// hourly access-token refresh, so the keychain item's dates and the token file's size and mtime change for the same
// account too; replacing every agy acp process each hour drops live streams for nothing. The stamp is therefore who
// the token belongs to: the signed-in email and the refresh token, both hashed, never kept or logged in the clear.
// A token that does not parse falls back to a hash of its whole content, which still changes with any new sign-in.
const digest=value=>createHash("sha256").update(String(value)).digest("hex").slice(0,16);
function signInIdentity(text){const raw=String(text??"").trim();let json=raw;if(raw.startsWith(KEYRING_PREFIX))try{json=Buffer.from(raw.slice(KEYRING_PREFIX.length),"base64").toString("utf8")}catch{}try{const value=JSON.parse(json),token=value?.token&&typeof value.token=="object"?value.token:value,email=typeof value?.id_token_email=="string"?value.id_token_email:"",refresh=typeof token?.refresh_token=="string"?token.refresh_token:"";if(email||refresh)return`account:${digest(email)}:${digest(refresh)}`}catch{}return`content:${digest(raw)}`}
async function tokenFileStamp(agyDir){try{return`file:${signInIdentity(await readFile(join(agyDir,"antigravity-oauth-token"),"utf8"))}`}catch(error){return error?.code==="ENOENT"?"file:none":null}}
// The item's dates, read without its secret: a cheap check of whether the item was written at all.
function keychainStamp({program="/usr/bin/security",timeoutMs=5e3}={}){return new Promise(resolve=>{execFile(program,["find-generic-password","-s","gemini","-a","antigravity"],{timeout:timeoutMs,maxBuffer:65536,encoding:"utf8"},(error,stdout)=>{if(error)return resolve(error.code===44?"keychain:none":null);const dates={};for(const line of String(stdout).split("\n")){const m=KEYCHAIN_DATE.exec(line);m&&(dates[m[1]]=m[2])}resolve(dates.mdat?`keychain:${dates.cdat||""}:${dates.mdat}`:null)})})}
// The item's identity, read only after its dates changed. null when it cannot be read.
function keychainIdentity({program="/usr/bin/security",timeoutMs=5e3}={}){return new Promise(resolve=>{execFile(program,["find-generic-password","-s","gemini","-a","antigravity","-w"],{timeout:timeoutMs,maxBuffer:65536,encoding:"utf8"},(error,stdout)=>{if(error)return resolve(error.code===44?"keychain:none":null);resolve(`keychain:${signInIdentity(stdout)}`)})})}
function credentialStampReader({agyDir,keychain=!1,platform=process.platform,security}={}){const useKeychain=keychain&&platform==="darwin";let seenDates,seenIdentity;const keychainItem=async()=>{const dates=await keychainStamp(security);if(dates===null||dates==="keychain:none")return seenDates=seenIdentity=void 0,dates;if(dates===seenDates&&seenIdentity)return seenIdentity;const identity=await keychainIdentity(security);
// Unreadable secret: fall back to the dates, as before, and try again at the next check.
if(identity===null)return seenDates=seenIdentity=void 0,dates;return seenDates=dates,seenIdentity=identity,identity};return async()=>{const[file,item]=await Promise.all([tokenFileStamp(agyDir),useKeychain?keychainItem():"keychain:off"]);return file===null||item===null?null:`${file} ${item}`}}
// agy keeps its sign-in in the OS keyring, or in antigravity-oauth-token in its data directory where it can't use the
// keyring (an SSH session, say). After saving a token to the keyring, agy deletes that file as a leftover copy, so an
// agy Persona starts from the login session would sign out every agy that uses the file (#19904). While the file
// exists, keep this agy on it too; a value the environment already sets wins.
const FORCE_FILE_TOKEN_STORAGE="AGY_CLI_FORCE_FILE_TOKEN_STORAGE";
function fileSignInEnv(env=process.env){if(env[FORCE_FILE_TOKEN_STORAGE]!==void 0)return{};const agyDir=env.ANTIGRAVITY_CLI_CONFIG_DIR||join(env.HOME||homedir(),".gemini","antigravity-cli");return existsSync(join(agyDir,"antigravity-oauth-token"))?{[FORCE_FILE_TOKEN_STORAGE]:"1"}:{}}
export{credentialStampReader,fileSignInEnv,keychainIdentity,keychainStamp,signInIdentity,tokenFileStamp};

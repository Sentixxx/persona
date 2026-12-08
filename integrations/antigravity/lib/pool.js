import{resolve}from"node:path";import{nativeAuthError}from"./errors.js";import{API_KEY_METHOD,geminiKeyMode}from"./provider.js";const NATIVE_UNSET=["GEMINI_API_KEY","GOOGLE_GEMINI_BASE_URL","PERSONA_AGY_MODEL_PROVIDER"];function channelKey(spec){return`${spec.id}\0${spec.authMode}\0${spec.rev}`}function normalizeChannel(raw,fallbackEnv,agyDir){if(raw&&typeof raw=="object"){const env=raw.env&&typeof raw.env=="object"?{...raw.env}:null,id=typeof raw.id=="string"&&raw.id.trim()?raw.id.trim():"native",hasKey=!!(env&&String(env.GEMINI_API_KEY||"").trim()),authRaw=(typeof raw.auth_mode=="string"?raw.auth_mode:typeof raw.authMode=="string"?raw.authMode:"").trim().toLowerCase(),keyMode=authRaw?authRaw===API_KEY_METHOD||authRaw==="gemini":hasKey,spec={id,authMode:keyMode?API_KEY_METHOD:"oauth",rev:typeof raw.rev=="string"?raw.rev.trim():"",env,keyMode};return spec.key=channelKey(spec),spec}const keyMode=geminiKeyMode({env:fallbackEnv,agyDir}),spec={id:"native",authMode:keyMode?API_KEY_METHOD:"oauth",rev:"",env:null,keyMode};return spec.key=channelKey(spec),spec}class AgyAcpPool {
  constructor({ defaultSpec, defaultCwd, make }) {
    this.defaultSpec = defaultSpec
    this.defaultCwd = defaultCwd || process.cwd()
    this.make = make
    this.binaryGen = 0
    this.pools = new Map
    this.latestByChannel = new Map
    this.sessionPools = new Map
    this.defaultKey = this.keyFor(defaultSpec, this.defaultCwd)
    this.defaultAcp = make(defaultSpec, this.defaultKey, this.binaryGen)
    this.pools.set(this.defaultKey, this.defaultAcp)
    this.latestByChannel.set(defaultSpec.id, defaultSpec.key)
  }
  keyFor(spec, cwd, gen = this.binaryGen) {
    return `${spec.key}\0${resolve(cwd || this.defaultCwd)}\0g${gen}`
  }
  bumpBinaryGeneration() {
    this.binaryGen++
    this.defaultKey = this.keyFor(this.defaultSpec, this.defaultCwd)
    this.defaultAcp = this.make(this.defaultSpec, this.defaultKey, this.binaryGen)
    this.pools.set(this.defaultKey, this.defaultAcp)
    return this.binaryGen
  }
  get(spec, cwd, opts) {
    const s = spec || this.defaultSpec, key = this.keyFor(s, cwd)
    let acp = this.pools.get(key)
    if (!acp) {
      acp = this.make(s, key, this.binaryGen)
      this.pools.set(key, acp)
    }
    if (s.id !== 'native' && (opts?.markLatest !== false || !this.latestByChannel.has(s.id))) this.latestByChannel.set(s.id, s.key)
    return acp
  }
  bindSession(rawId, spec, cwd) {
    if (rawId && spec) this.sessionPools.set(rawId, this.keyFor(spec, cwd))
  }
  poolKeyOf(rawId) {
    return this.sessionPools.get(rawId) || this.defaultKey
  }
  forSession(rawId) {
    const key = this.sessionPools.get(rawId)
    return key && this.pools.get(key) || this.defaultAcp
  }
  isSuperseded(key, acp) {
    if (typeof acp?.binaryGen === 'number' && acp.binaryGen !== this.binaryGen) return true
    const spec = acp?.channelSpec, id = spec?.id
    return !!(id && id !== 'native' && this.latestByChannel.get(id) && this.latestByChannel.get(id) !== spec.key)
  }
  hasActiveExtra() {
    for (const [key, acp] of this.pools) {
      if (key !== this.defaultKey && (acp.proc || acp.recycling || this.isSuperseded(key, acp))) return true
    }
    return false
  }
  entries() { return this.pools.entries() }
  values() { return this.pools.values() }
  delete(key, acp) {
    if (this.pools.get(key) === acp) this.pools.delete(key)
    for (const [rawId, k] of this.sessionPools) if (k === key) this.sessionPools.delete(rawId)
  }
}class NativeOAuthRecovery{constructor({timeoutMs=15e3,cooldownMs=6e4,now=Date.now}={}){this.timeoutMs=timeoutMs,this.cooldownMs=cooldownMs,this.now=now,this.generation=0,this.retryAt=0,this.flight=null}fail(reason,log){return this.retryAt=this.now()+this.cooldownMs,log(JSON.stringify({event:"agy_native_auth_refresh",outcome:reason,cooldownMs:this.cooldownMs})),nativeAuthError(reason)}async refresh(generation,authenticate,log){if(this.flight)return this.flight;if(this.now()<this.retryAt)throw log(JSON.stringify({event:"agy_native_auth_refresh",outcome:"cooldown"})),nativeAuthError("cooldown");if(generation!==this.generation)return;this.flight=(async()=>{log(JSON.stringify({event:"agy_native_auth_refresh",outcome:"started",timeoutMs:this.timeoutMs}));try{await authenticate(this.timeoutMs),this.generation++,this.retryAt=0,log(JSON.stringify({event:"agy_native_auth_refresh",outcome:"succeeded"}))}catch(error){throw this.fail(error?.acpTimeout?"timeout":"failed",log)}})();try{return await this.flight}finally{this.flight=null}}}function isNativeOAuthChannel(spec){return spec?.id==="native"&&spec.authMode==="oauth"&&!spec.keyMode&&!NATIVE_UNSET.some(k=>spec.env?.[k]!=null&&String(spec.env[k]).trim())}export{AgyAcpPool,NATIVE_UNSET,NativeOAuthRecovery,channelKey,isNativeOAuthChannel,normalizeChannel};

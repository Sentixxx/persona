var c=/^agent execution terminated due to error\.?$/i,R=/^(?:api error:\s*)?the stream was interrupted\.?(?:\s+please continue\b.*)?$/is;function _(r){return typeof r=="string"&&R.test(r.trim())}function f(r){return r?.type==="ERROR_MESSAGE"&&_(r.error||r.content)}var D=/^agent executor error: expected (?:pending )?tool step at index \d+, got (?:status CORTEX_STEP_STATUS_[A-Z_]+|CORTEX_STEP_TYPE_[A-Z_]+)$/;function S(r,t,x){if(r?.type!=="CORTEX_STEP_TYPE_ERROR_MESSAGE"||["CORTEX_STEP_STATUS_CANCELLED","CORTEX_STEP_STATUS_CANCELED"].includes(r.status))return null;let e=r.errorMessage?.error;if(!e)return null;let o=[e.shortError,e.modelErrorMessage].find((i)=>typeof i=="string"&&i.trim()),n=e.userErrorMessage||e.modelErrorMessage||e.shortError;if(typeof n=="string"&&c.test(n.trim())&&o&&(n=o),typeof n!="string"||!n.trim()||_(n))return null;let s={turn_error:n.trim()},a;try{a=typeof e.details=="string"?JSON.parse(e.details):e.details}catch{}let E=Array.isArray(a?.error?.details)?a.error.details:[],u=E.find((i)=>i?.reason==="QUOTA_EXHAUSTED")?.metadata?.quotaResetTimeStamp;return typeof u=="string"&&Number.isFinite(Date.parse(u))?(s.turn_error_kind="usage_limit",s.turn_error_resets_at=new Date(u).toISOString()):/^(?:⚠\uFE0F?\s*)?Verification Required\b/i.test(s.turn_error)&&(s.turn_error_kind="user"),classifyHttpError(s,Number(e.errorCode),E,a?.error?.message,x),x?.recover&&D.test(s.turn_error)&&(x.tools?.length&&/CANCELL?ED$/.test(s.turn_error)&&(s.turn_error+=` (not run: ${x.tools.join(", ")})`),s.turn_error_kind="transient",s.turn_error_code="runtime_step_desync"),{step_index:t,type:"ERROR_MESSAGE",status:"DONE",created_at:r.metadata?.createdAt,content:s.turn_error,turn_error:s}}
const capacityUnavailable = /\b(?:no capacity(?:\s+available)?|at capacity|capacity\s+(?:is\s+)?(?:temporarily\s+)?unavailable)\b/i;
const bareInvalidArgument = /^(?:INVALID_ARGUMENT \(code 400\): )?Request contains an invalid argument\.?$/;
function classifyHttpError(out, code, details = [], providerMessage, recovery) {
  if (code === 400 && !out.turn_error_kind && !out.turn_error_code && bareInvalidArgument.test(out.turn_error.trim()) &&
      (providerMessage === undefined || typeof providerMessage === "string" && bareInvalidArgument.test(providerMessage.trim())) &&
      details.every(entry => entry && typeof entry === "object" && !Array.isArray(entry) && !entry.reason &&
        (entry.fieldViolations == null || Array.isArray(entry.fieldViolations) && !entry.fieldViolations.length))) {
    out.turn_error_kind = "transient";
    out.turn_error_code = "upstream_invalid_argument";
    if (recovery?.recover && recovery.tools?.length) out.turn_error += ` (not run: ${recovery.tools.join(", ")})`;
    return;
  }
  if (code === 429) out.turn_error_code = "rate_limited";
  if (code >= 400 && code < 500) {
    if (![401, 408, 429].includes(code) && !out.turn_error_kind) {
      out.turn_error_kind = "user";
      const reason = details.find((detail) => typeof detail?.reason === "string" && detail.reason)?.reason;
      if (reason && !out.turn_error.includes(reason)) out.turn_error += ` (${reason})`;
    }
    return;
  }
  if (!out.turn_error_kind && !out.turn_error_code && (code === 503 || capacityUnavailable.test(out.turn_error)) &&
      !details.some((detail) => detail?.reason === "QUOTA_EXHAUSTED") &&
      !/\b(?:429|too many requests|rate[ _-]?limit(?:ed)?|individual quota reached|quota_exhausted|verification required)\b/i.test(out.turn_error)) {
    out.turn_error_kind = "transient";
    out.turn_error_code = "capacity_unavailable";
  }
}
var l=/^⚠ ([A-Z][A-Z_]* \(code (\d{3})\): [^\n]+)$/;function m(r){let t=typeof r=="string"&&l.exec(r.trim());if(!t){const verify=typeof r=="string"&&/^⚠\uFE0F?\s+(Verification Required\b[^\n]*)$/i.exec(r.trim());return verify?{turn_error:verify[1].trim(),turn_error_kind:"user"}:null}let e={turn_error:t[1]};return classifyHttpError(e,Number(t[2])),e}export{D as STEP_DESYNC,f as isInterruptedErrorStep,_ as isInterruptedErrorText,S as nativeErrorStep,m as streamedErrorInfo};

// Inspect only protocol error discriminators; never copy provider payloads into recovery errors.
function isAuthenticationRequired(error) {
  return [error?.code, error?.message, error?.data?.code, error?.data?.reason, error?.data?.error?.code]
    .some(value => typeof value === "string" && /\bauth(?:entication)?[ _-]required\b/i.test(value));
}
function nativeAuthError(reason) {
  const messages = {
    failed: "Native Antigravity authentication refresh failed. Sign in with the CLI before retrying.",
    timeout: "Native Antigravity authentication refresh timed out. Sign in with the CLI before retrying.",
    cooldown: "Native Antigravity authentication refresh is cooling down after a failed attempt. Try again later.",
    paused: "Native Antigravity automatic sign-in recovery is paused after a failed interactive attempt. Sign in with the CLI, or let the network recover; a completed conversation or a new CLI sign-in resumes it.",
    retry_exhausted: "Native Antigravity still requires authentication after refresh. Sign in with the CLI before retrying.",
    prompt_started: "Antigravity requires authentication after prompt activity. The prompt was not replayed.",
    connection_changed: "Antigravity connection changed during authentication refresh. The request was not replayed.",
    cancelled: "Antigravity prompt was cancelled during authentication refresh. The prompt was not replayed.",
  };
  return Object.assign(new Error(messages[reason]), { code: "auth_required", authRecovery: reason, noPromptReplay: true });
}
export { isAuthenticationRequired, nativeAuthError };

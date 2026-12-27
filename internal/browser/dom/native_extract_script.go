package dom

import (
	"encoding/json"
	"strconv"
)

// The one-shot extraction script runs inside nativePagePrefix and
// nativeFieldFunctions, so the readable-root choice (readableRoot), the
// visibility rule (readableElement: script/style/noscript/template, display
// none, visibility hidden, at any depth, memoized per element), the form-value
// withholding (fieldWithheld) and the whitespace normalisation are today's
// code, not copies. What changes: no node, character or element counts. The
// walk is bounded by the content cap (bytes, measured as UTF-8) and a time
// budget; hitting either is returned as an error with the measurement.
//
// The walk result is too big for one bridge reply (READ_RESULT_CAP, 128K
// UTF-16 units), so it is kept in the page under a host-generated token and
// pulled in chunks by nativeExtractChunkExpression.
const nativeExtractFunctions = `
var X={t0:0,visited:0,bytes:0,over:false,timedOut:false,deep:0,returned:0,units:0};
function xnow(){try{return performance.now();}catch(_){return Date.now();}}
function xutf8(s){var n=0,len=s.length,c,d;for(var i=0;i<len;i++){c=s.charCodeAt(i);if(c<0x80)n++;else if(c<0x800)n+=2;else if(c>=0xD800&&c<=0xDBFF&&i+1<len&&(d=s.charCodeAt(i+1))>=0xDC00&&d<=0xDFFF){n+=4;i++;}else n+=3;}return n;}
function xbudget(){if((X.visited&127)===0&&xnow()-X.t0>BUDGET_MS){X.timedOut=true;return true;}return false;}
function xtext(root){
  var parts=[],walker=document.createTreeWalker(root,5,null),node;
  // nextWalked inlined so every node the walker passes is counted
  while((node=walker.nextNode())){
    X.visited++;
    if(xbudget())break;
    if(node.nodeType===1){if(node.localName!=="input"&&node.localName!=="textarea")continue;}else if(textareaText(node))continue;
    var el=node.nodeType===1?node:node.parentElement;
    if(el&&!readableElement(el))continue;
    var raw=node.nodeType===1?fieldShownText(node,true):String(node.nodeValue||"");
    var value=raw.replace(/\s+/g," ").trim();
    if(!value)continue;
    var segment=(X.units?" ":"")+value;
    X.units+=segment.length;X.bytes+=xutf8(segment);
    if(X.bytes>CAP_BYTES)X.over=true;
    if(!X.over)parts.push(segment);
  }
  return parts.join("");
}
function xelements(root,includeRoot){
  var out=[],walker=document.createTreeWalker(root,1,null),el=includeRoot?root:walker.nextNode();
  for(;el;el=walker.nextNode()){
    X.visited++;
    if(xbudget())break;
    var tag=String(el.tagName||"").toLowerCase(),role=String(el.getAttribute&&el.getAttribute("role")||"");
    if(!/^(h[1-6]|a|button|input|textarea|select|img)$/.test(tag)&&!role)continue;
    var rect=el.getBoundingClientRect(),href=el.getAttribute&&el.getAttribute("href")||"";
    var saved=state.visited;state.visited=0;var selector=cssPath(el);state.visited=saved;
    var item={tag:tag,role:clip(role,200),text:textWalk(el,200,32,true),href:clip(href,4096),selector:selector,
      x:Math.round(rect.x),y:Math.round(rect.y),width:Math.round(rect.width),height:Math.round(rect.height),visible:visible(el,rect)};
    if(tag==="input"||tag==="textarea"||tag==="select")readField(el,tag,item);
    X.returned++;X.bytes+=xutf8(JSON.stringify(item))+1;
    if(X.bytes>CAP_BYTES)X.over=true;
    if(!X.over)out.push(item);
  }
  return out;
}
function xhash(s){var h=0x811c9dc5;for(var i=0;i<s.length;i++){h^=s.charCodeAt(i);h=Math.imul(h,0x01000193)>>>0;}return h;}
`

// nativeExtractBody returns only a small header; the payload stays in the page.
const nativeExtractBody = `
var stage="select";
try {
  X.t0=xnow();state.cap=Infinity;fieldState.budget=Infinity;
  var scope=null,match=0,rootTag="";
  if(SELECTOR!==null){
    try{var all=document.querySelectorAll(SELECTOR);match=all.length;scope=all[0]||null;}
    catch(_){return JSON.stringify({error:"selector_invalid",stage:stage});}
    if(!scope)return JSON.stringify({error:"selector_no_match",stage:stage,match_count:0});
  }
  stage="text";
  var textRoot=scope||readableRoot();rootTag=String(textRoot&&textRoot.tagName||"").toLowerCase();
  var text=xtext(textRoot),elements=[];
  stage="elements";
  if(KIND==="elements"&&!X.timedOut)elements=scope?xelements(scope,true):xelements(document.documentElement||document,false);
  stage="header";
  var head={url:String(location.href||""),title:clip(String(document.title||""),512),
    document_ready_state:String(document.readyState||"").slice(0,64),viewport:readViewport(),match_count:match,root_tag:rootTag.slice(0,64),
    stats:{visited_nodes:X.visited,document_elements:document.getElementsByTagName("*").length,walk_ms:Math.round(xnow()-X.t0),
      content_bytes:X.bytes,measured_complete:!X.timedOut,deep_text_nodes_skipped:X.deep,elements:X.returned,root_scan_limited:state.rootScanLimited},
    form_values:{read:fieldState.read,withheld:fieldState.withheld,withheld_reasons:fieldState.reasons},label_clips:state.reasons};
  if(X.over){head.error="size_limit";head.cap_bytes=CAP_BYTES;return JSON.stringify(head);}
  if(X.timedOut){head.error="time_budget";head.budget_ms=BUDGET_MS;return JSON.stringify(head);}
  stage="store";
  var payload=JSON.stringify({text:text,elements:elements});
  var key=Symbol.for("gormlin.extract.holders"),holders=window[key];
  if(!holders){holders=new Map();Object.defineProperty(window,key,{value:holders,configurable:true});}
  holders.set(TOKEN,{p:payload,at:Date.now()});
  try{setTimeout(function(){holders.delete(TOKEN);},TTL_MS);}catch(_){}
  head.payload_units=payload.length;head.payload_hash=xhash(payload);
  return JSON.stringify(head);
} catch (_) {
  return JSON.stringify({error:"evaluation_failed",stage:stage});
}`

// nativeExtractExpression builds the one-shot walk. selector "" reads the
// readable root (text) and the whole document (elements), as read_page does.
func nativeExtractExpression(kind, selector, token string, origins FilledOrigins) string {
	sel := "null"
	if selector != "" {
		quoted, _ := json.Marshal(selector)
		sel = string(quoted)
	}
	vars := "var KIND=" + strconv.Quote(kind) + ",SELECTOR=" + sel + ",TOKEN=" + strconv.Quote(token) +
		",CAP_BYTES=" + strconv.Itoa(ExtractContentCapBytes) + ",BUDGET_MS=" + strconv.FormatInt(ExtractWalkBudget.Milliseconds(), 10) +
		",TTL_MS=" + strconv.FormatInt(extractHolderTTL.Milliseconds(), 10) + ";\n"
	return nativePagePrefix + origins.functions() + "\n" + nativeExtractFunctions + vars + nativeExtractBody + "\n})()"
}

// nativeExtractChunkExpression returns "+<end>;<units offset..end>" or a
// "!reason" refusal. A chunk never ends between the halves of a surrogate
// pair, so every chunk converts to UTF-8 intact. The holder is deleted with
// the last chunk, or by its own timer, or when it is found expired.
func nativeExtractChunkExpression(token string, offset int) string {
	return `(function(){var k=Symbol.for("gormlin.extract.holders"),m=window[k],t=` + strconv.Quote(token) + `;
var h=m&&typeof m.get==="function"?m.get(t):null;
if(!h||typeof h.p!=="string")return "!missing";
if(Date.now()-h.at>` + strconv.FormatInt(extractHolderTTL.Milliseconds(), 10) + `){m.delete(t);return "!expired";}
var s=h.p,a=` + strconv.Itoa(offset) + `,b=Math.min(s.length,a+` + strconv.Itoa(extractChunkUnits) + `);
if(a>s.length)return "!range";
if(b<s.length){var c=s.charCodeAt(b-1);if(c>=0xD800&&c<=0xDBFF)b--;}
if(b>=s.length)m.delete(t);
return "+"+b+";"+s.substring(a,b);})()`
}

// nativeExtractReleaseExpression drops a holder the host will not finish
// pulling (a failed or cancelled transfer).
func nativeExtractReleaseExpression(token string) string {
	return `(function(){try{var m=window[Symbol.for("gormlin.extract.holders")];if(m)m.delete(` + strconv.Quote(token) + `);}catch(_){}return "";})()`
}

package dom

import "strconv"

func nativePageExpression(format string, offset int, origins FilledOrigins) string {
	paged := "false"
	if format == "text" {
		paged = "true"
	}
	vars := "var PAGED=" + paged + ",PAGE_OFFSET=" + strconv.Itoa(offset) + ";\n"
	return nativePagePrefix + nativeReadablePageFunction + origins.functions() + "\n" + vars + nativePageBody(format) + "\n})()"
}

func nativePageBody(format string) string {
	elements := "[]"
	if format == "elements" {
		elements = `collectElements()`
	}
	return `
try {
  var elements=` + elements + `;
  var page={offset:0,next:null,total:null},text;
  if(PAGED){page=readReadablePage(PAGE_OFFSET);text=page.text;}else{text=readReadableText();}
  var result={
    url:clip(String(location.href||""),4096),
    title:clip(String(document.title||""),512),
    document_ready_state:(function(){try{var value=String(document.readyState||"");return value==="loading"||value==="interactive"||value==="complete"?value:(value===""?"unavailable":value.slice(0,64));}catch(_){return "unavailable";}})(),
    text:text,text_offset:page.offset,next_offset:page.next,total_chars:page.total,elements:elements,viewport:readViewport(),
    truncated:state.truncated,truncation_reasons:state.reasons,
    form_values:{read:fieldState.read,withheld:fieldState.withheld,withheld_reasons:fieldState.reasons},
    limits:{max_nodes:5000,max_elements:256,max_text_chars:20000,visited_nodes:state.visited,returned_elements:state.returned,root_candidate_scan_limited:state.rootScanLimited}
  };
  return JSON.stringify(result);
} catch (_) {
  return JSON.stringify({error:"evaluation_failed"});
}`
}

const nativePagePrefix = `(function(){
var state={visited:0,returned:0,truncated:false,reasons:[],rootScanLimited:false,cap:5000,walkEnded:false,vis:new Map()};
function noteTruncation(reason){state.truncated=true;if(state.reasons.indexOf(reason)<0)state.reasons.push(reason);}
function clip(value,limit){value=String(value||"");if(value.length>limit){noteTruncation("field_char_limit");return value.substring(0,limit);}return value;}
// readableElement: el is readable iff it is not script/style/noscript/template,
// its computed style is not display:none or visibility:hidden, and its parent
// is readable. No depth limit; each element's verdict is computed once per
// evaluation (state.vis), so a parent already found unreadable costs nothing.
function readableElement(el){
  if(!el)return true;
  var hit=state.vis.get(el);if(hit!==undefined)return hit;
  var stack=[],cur=el,base=true;
  while(cur){hit=state.vis.get(cur);if(hit!==undefined){base=hit;break;}stack.push(cur);cur=cur.parentElement;}
  for(var i=stack.length-1;i>=0;i--){
    var e=stack[i],ok=false;
    if(base){
      var tag=String(e.tagName||"").toLowerCase();
      if(tag!=="script"&&tag!=="style"&&tag!=="noscript"&&tag!=="template"){
        try{var style=getComputedStyle(e);ok=!(style.display==="none"||style.visibility==="hidden");}catch(_){ok=false;}
      }
    }
    state.vis.set(e,ok);base=ok;
  }
  return base;
}
function readableTextNode(node){return readableElement(node.nodeType===1?node:node.parentElement);}
function textWalk(root,limit,nodeLimit,markTruncated){
  if(!root)return "";
  var out="",walker=document.createTreeWalker(root,5,null),node,count=0,rawScanned=0;
  var rawScanLimit=Math.min(320000,Math.max(8192,limit*16));
  while(count<nodeLimit&&state.visited<state.cap&&(node=nextWalked(walker))){
    count++;state.visited++;
    if(!readableTextNode(node))continue;
    var raw=node.nodeType===1?fieldShownText(node,markTruncated):String(node.nodeValue||""),rawRemaining=rawScanLimit-rawScanned;
    if(rawRemaining<=0){if(markTruncated)noteTruncation("raw_text_scan_limit");break;}
    var inspected=raw.substring(0,rawRemaining),scanLimited=inspected.length<raw.length;
    rawScanned+=inspected.length;
    var value=inspected.replace(/\s+/g," ").trim();
    if(scanLimited&&markTruncated)noteTruncation("raw_text_scan_limit");
    if(!value){if(scanLimited)break;continue;}
    var segment=(out.length?" ":"")+value;
    if(out.length+segment.length>limit){out+=segment.substring(0,Math.max(0,limit-out.length));if(markTruncated)noteTruncation("text_char_limit");break;}
    out+=segment;
    if(scanLimited)break;
  }
  if(markTruncated)state.walkEnded=!node;
  if(markTruncated&&(count>=nodeLimit||state.visited>=state.cap)&&nextWalked(walker)){
    if(count>=nodeLimit)noteTruncation("text_node_limit");
    if(state.visited>=state.cap)noteTruncation("node_visit_limit");
  }
  return out;
}
function readableRoot(){
  var best=null,bestLength=0,walker=document.createTreeWalker(document.documentElement||document,1,null),node,count=0,candidateCount=0;
  while(state.visited<5000&&(node=walker.nextNode())){
    count++;state.visited++;
    if(count>256){state.rootScanLimited=true;break;}
    var tag=String(node.tagName||"").toLowerCase(),role=String(node.getAttribute&&node.getAttribute("role")||"").toLowerCase();
    if(tag!=="article"&&tag!=="main"&&role!=="main")continue;
    if(candidateCount++>=16)continue;
    var sample=textWalk(node,400,16,false);
    if(sample.length>bestLength){best=node;bestLength=sample.length;}
  }
  if(state.visited>=5000)noteTruncation("node_visit_limit");
  return best&&bestLength>=400?best:(document.body||document.documentElement);
}
function cssPath(el){
  var parts=[],depth=0,complete=true;
  while(el&&el.nodeType===1){
    if(++depth>24){complete=false;noteTruncation("selector_depth_limit");break;}
    var id=String(el.id||"");
    if(id){var escaped=(window.CSS&&typeof window.CSS.escape==="function")?window.CSS.escape(id):id.replace(/[^a-zA-Z0-9_-]/g,"\\\\$&");if(escaped.length>1024){complete=false;noteTruncation("selector_char_limit");break;}parts.unshift("#"+escaped);el=null;break;}
    var tag=String(el.tagName||"div").toLowerCase(),nth=1,sib=el;
    var siblings=0;
    while((sib=sib.previousElementSibling)){if(++siblings>256){complete=false;noteTruncation("selector_sibling_limit");break;}if(state.visited>=5000){complete=false;noteTruncation("node_visit_limit");break;}state.visited++;if(sib.tagName===el.tagName)nth++;}
    if(!complete)break;
    parts.unshift(tag+(nth>1?":nth-of-type("+nth+")":""));el=el.parentElement;
  }
  if(el||!complete){if(complete)noteTruncation("selector_incomplete");return "";}
  var path=parts.join(">");
  if(path.length>1024){noteTruncation("selector_char_limit");return "";}
  return path;
}
function visible(el,rect){
  var style=getComputedStyle(el);return rect.width>0&&rect.height>0&&style.visibility!=="hidden"&&style.display!=="none";
}
function collectElements(){
  var out=[],walker=document.createTreeWalker(document.documentElement||document,1,null),el;
  while(state.visited<5000&&(el=walker.nextNode())){
    state.visited++;
    var tag=String(el.tagName||"").toLowerCase(),role=String(el.getAttribute&&el.getAttribute("role")||"");
    if(!/^(h[1-6]|a|button|input|textarea|select|img)$/.test(tag)&&!role)continue;
    if(out.length>=256){noteTruncation("element_limit");break;}
    var rect=el.getBoundingClientRect(),href=el.getAttribute&&el.getAttribute("href")||"";
    var item={
      tag:tag,role:clip(role,200),text:textWalk(el,200,32,true),
      href:clip(href,4096),selector:cssPath(el),
      x:Math.round(rect.x),y:Math.round(rect.y),
      width:Math.round(rect.width),height:Math.round(rect.height),
      visible:visible(el,rect)
    };
    if(tag==="input"||tag==="textarea"||tag==="select")readField(el,tag,item);
    out.push(item);
    state.returned=out.length;
  }
  if(state.visited>=5000&&walker.nextNode())noteTruncation("node_visit_limit");
  return out;
}
function readReadableText(){
  if(state.visited>=5000){noteTruncation("node_visit_limit");return "";}
  return textWalk(readableRoot(),20000,5000,true).replace(/\n{3,}/g,"\n\n").trim();
}` + nativeViewportFunction

func nativeTargetExpression(selector string) string {
	return nativeTargetPrefix + strconv.Quote(selector) + nativeTargetSuffix
}

const nativeTargetPrefix = `(function(){var selector=`

const nativeTargetSuffix = `;
var el;
try { el=document.querySelector(selector); }
catch (_) { return JSON.stringify({error:"invalid_selector"}); }
try {
  if(!el)return JSON.stringify({error:"element_not_found"});
  el.scrollIntoView({block:"center",inline:"center",behavior:"instant"});
  var rect=el.getBoundingClientRect(),style=getComputedStyle(el);
  if(rect.width<=0||rect.height<=0||style.visibility==="hidden"||style.display==="none"){
    return JSON.stringify({error:"not_visible"});
  }
  var hazard="",reason="",cx=Math.round(rect.left+rect.width/2),cy=Math.round(rect.top+rect.height/2);
  if(rect.left<0||rect.top<0||rect.right>innerWidth||rect.bottom>innerHeight){
    hazard="off-viewport";reason="target rectangle is outside the viewport";
  }else if(el.disabled||el.getAttribute("aria-disabled")==="true"){
    hazard="disabled";reason="target is disabled";
  }else{
    var hit=document.elementFromPoint(cx,cy);
    if(!hit||(hit!==el&&!el.contains(hit))){
      hazard="covered";reason="target centre is covered by another element";
    }
  }
  if(!hazard&&el.tagName==="SELECT"){
    hazard="select";reason="target is a native select";
  }else if(!hazard){
    var role=(el.getAttribute("role")||"").toLowerCase();
    if(role==="combobox"||role==="listbox"||el.hasAttribute("aria-autocomplete")||el.hasAttribute("aria-haspopup") ){
      hazard="combobox";reason="target is an ARIA selection widget";
    }
  }
  return JSON.stringify({
    ok:true,url:String(location.href||"").substring(0,4096),
    title:String(document.title||"").substring(0,512),
    rect:{x:Math.round(rect.x),y:Math.round(rect.y),width:Math.round(rect.width),height:Math.round(rect.height)},
    hazard:hazard,reason:reason
  });
} catch (_) { return JSON.stringify({error:"evaluation_failed"}); }
})()`

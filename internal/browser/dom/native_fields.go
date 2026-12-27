package dom

import (
	"encoding/json"
	"strconv"
)

// A page read shows what a person sees in a form: the text in a text box or
// text area as it is now, a select's chosen option, a checkbox's state. A field
// the page declares secret is never read, so its value cannot reach a model:
// a password, hidden or file input, a field whose autocomplete names a card
// (cc-*), a one-time code or a password, and a field the page masks with
// -webkit-text-security. The page script below makes that decision; the result
// carries it per element (value_withheld) and as counts (form_values).

const (
	// nativeMaxFieldValue bounds one control's value; nativeFieldValueBudget
	// bounds all of them in one read, so a page of large text areas cannot
	// push the read past the renderer's result cap.
	nativeMaxFieldValue    = 2000
	nativeFieldValueBudget = 8000
)

// FieldValues counts the form controls one read decided on: values read, and
// values withheld with the reasons the page itself declared.
type FieldValues struct {
	Read            int      `json:"read"`
	Withheld        int      `json:"withheld"`
	WithheldReasons []string `json:"withheld_reasons,omitempty"`
}

var fieldWithheldReasons = map[string]bool{"password": true, "hidden": true, "file": true,
	"autocomplete": true, "masked": true, "unreadable": true, "filled_origin": true, "once_password": true}

type FilledOrigins struct {
	sites []string
	all   bool
	// Watched marks a page that runs cef/agent_fields.js, so a read asks it first and withholds when it is missing.
	Watched bool
}

func (o *FilledOrigins) Add(origin string) {
	if o.all {
		return
	}
	for _, site := range o.sites {
		if site == origin {
			return
		}
	}
	if len(o.sites) == 16 {
		o.all = true
		o.sites = nil
		return
	}
	o.sites = append(o.sites, origin)
}

func (o FilledOrigins) functions() string {
	test := "false"
	if o.all {
		test = "true"
	}
	for _, site := range o.sites {
		literal, _ := json.Marshal(site)
		test += "||location.origin===" + string(literal)
	}
	return "var filledOrigin=" + test + ",watchedFields=" + strconv.FormatBool(o.Watched) + ";\n" + nativeFieldFunctions
}

func withheldReason(reason string) string {
	if reason == "" || fieldWithheldReasons[reason] {
		return reason
	}
	return "unreadable"
}

// NormalizeTargetValueWithheldReason preserves known classifier reasons and
// collapses any unknown page-returned reason to the stable unreadable outcome.
func NormalizeTargetValueWithheldReason(reason string) string {
	if reason == "" {
		return ""
	}
	return withheldReason(reason)
}

func normalizeFieldValues(values FieldValues) FieldValues {
	values.Read, values.Withheld = max(values.Read, 0), max(values.Withheld, 0)
	var reasons []string
	for _, reason := range values.WithheldReasons {
		if reason != "" {
			reasons = appendReason(reasons, withheldReason(reason))
		}
	}
	values.WithheldReasons = reasons
	return values
}

// clipFieldValue bounds one element's form value as the page script does and
// reports whether it had to cut it.
func clipFieldValue(element *SnapshotElement) bool {
	element.ValueWithheld = withheldReason(element.ValueWithheld)
	if element.Value == nil {
		return false
	}
	value, clipped := clip(*element.Value, nativeMaxFieldValue)
	element.Value = &value
	element.ValueTruncated = element.ValueTruncated || clipped
	return clipped
}

// nativeFieldFunctions joins the page-read prefix. textWalk visits text
// boxes and text areas through nextWalked and reads them with fieldShownText;
// a text area's child text is the content it started with, not what it holds
// now, so it is skipped. collectElements adds readField to each input,
// textarea and select. noteField counts each control once per read.
var nativeFieldFunctions = `
var fieldState={read:0,withheld:0,reasons:[],budget:` + strconv.Itoa(nativeFieldValueBudget) + `},fieldSeen=new WeakSet();
var fieldNotText={checkbox:1,radio:1,image:1,range:1,color:1};
function fieldWithheld(el){
  var textField=el.localName==="input"||el.localName==="textarea";
  if(watchedFields&&textField){var once=window.__gormlinFieldOnce;if(typeof once!=="function")return "unreadable";if(once(el)!==false)return "once_password";}
  if(el.localName==="input"){var type=String(el.type||"").toLowerCase();if(type==="password"||type==="hidden"||type==="file")return type;}
  var tokens=String(el.getAttribute("autocomplete")||"").toLowerCase().split(/\s+/);
  for(var i=0;i<tokens.length;i++){var token=tokens[i];if(token.indexOf("cc-")===0||token==="one-time-code"||token==="current-password"||token==="new-password")return "autocomplete";}
  try{var mask=getComputedStyle(el).getPropertyValue("-webkit-text-security");if(mask&&mask!=="none")return "masked";}catch(_){return "unreadable";}
  if(filledOrigin&&textField)return "filled_origin";
  return "";
}
function noteField(el,withheld){
  if(fieldSeen.has(el))return;
  fieldSeen.add(el);
  if(!withheld){fieldState.read++;return;}
  fieldState.withheld++;if(fieldState.reasons.indexOf(withheld)<0)fieldState.reasons.push(withheld);
}
function textareaText(node){var parent=node.parentElement;return !!parent&&parent.localName==="textarea";}
function nextWalked(walker){
  var node;
  while((node=walker.nextNode())){
    if(node.nodeType===1){if(node.localName==="input"||node.localName==="textarea")return node;continue;}
    if(!textareaText(node))return node;
  }
  return null;
}
function fieldShownText(el,record){
  if(el.localName==="input"&&fieldNotText[String(el.type||"").toLowerCase()])return "";
  var withheld=fieldWithheld(el);
  if(record)noteField(el,withheld);
  return withheld?"":String(el.value==null?"":el.value);
}
function selectedText(el){
  var parts=[],options=el.selectedOptions||[],length=0;
  for(var i=0;i<options.length&&length<=` + strconv.Itoa(nativeMaxFieldValue) + `;i++){var text=String(options[i].text||"").replace(/\s+/g," ").trim();parts.push(text);length+=text.length+1;}
  return parts.join("\n");
}
function readField(el,tag,item){
  var type=tag==="input"?String(el.type||"").toLowerCase():"";
  if(type==="checkbox"||type==="radio")item.checked=!!el.checked;
  var withheld=fieldWithheld(el);
  noteField(el,withheld);
  if(withheld){item.value_withheld=withheld;return;}
  var value=tag==="select"?selectedText(el):String(el.value==null?"":el.value);
  var limit=Math.max(0,Math.min(` + strconv.Itoa(nativeMaxFieldValue) + `,fieldState.budget));
  if(value.length>limit)item.value_truncated=true;
  item.value=clip(value,limit);
  fieldState.budget-=item.value.length;
}`

// NativeTargetValueExpression builds the qualified post-input read using the
// same fieldWithheld classifier as page snapshots. It decides before touching
// el.value and returns no value for a withheld or unreadable classification.
func NativeTargetValueExpression(selector string, origins FilledOrigins) string {
	quoted, _ := json.Marshal(selector)
	return `(function(){` + origins.functions() + `
var el=document.querySelector(` + string(quoted) + `);
if(!el)return JSON.stringify({error:"target_missing"});
var withheld="";
try{withheld=fieldWithheld(el);}catch(_){withheld="unreadable";}
var metadata={url:String(location.href).slice(0,4096),title:String(document.title).slice(0,512)};
if(withheld)return JSON.stringify({value_withheld:withheld,url:metadata.url,title:metadata.title});
var raw=el.value,value=String(raw==null?"":raw);
return JSON.stringify({has_value:raw!=null,value:value.slice(0,20000),truncated:value.length>20000,url:metadata.url,title:metadata.title});})()`
}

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

	// nativeEditableDescendantBudget limits how many descendant nodes an
	// editable box may contain for its text to be read.
	nativeEditableDescendantBudget = 1000
)

// FieldValues counts the form controls one read decided on: values read, and
// values withheld with the reasons the page itself declared.
type FieldValues struct {
	Read            int      `json:"read"`
	Withheld        int      `json:"withheld"`
	WithheldReasons []string `json:"withheld_reasons,omitempty"`
}

var fieldWithheldReasons = map[string]bool{"password": true, "hidden": true, "file": true,
	"autocomplete": true, "masked": true, "unreadable": true}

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
  if(el.localName==="input"){var type=String(el.type||"").toLowerCase();if(type==="password"||type==="hidden"||type==="file")return type;}
  var tokens=String(el.getAttribute("autocomplete")||"").toLowerCase().split(/\s+/);
  for(var i=0;i<tokens.length;i++){var token=tokens[i];if(token.indexOf("cc-")===0||token==="one-time-code"||token==="current-password"||token==="new-password")return "autocomplete";}
  try{var mask=getComputedStyle(el).getPropertyValue("-webkit-text-security");if(mask&&mask!=="none")return "masked";}catch(_){return "unreadable";}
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
// the value and returns no value for a withheld or unreadable classification.
// A contenteditable box keeps what was typed in its children, not in .value,
// so it is read by its textContent; an input, textarea or select keeps .value.
// The textContent of a box is the text of everything inside it, so before that
// text is read every element inside is classified by the same fieldWithheld: if
// any would be withheld, is a form control of its own (whose textContent is not
// what it shows), cannot be classified, or the box holds more than
// nativeEditableDescendantBudget descendant nodes, the result is withheld and no
// text is read.
func NativeTargetValueExpression(selector string) string {
	quoted, _ := json.Marshal(selector)
	return `(function(){` + nativeFieldFunctions + `
var el=document.querySelector(` + string(quoted) + `);
if(!el)return JSON.stringify({error:"target_missing"});
var withheld="";
try{withheld=fieldWithheld(el);}catch(_){withheld="unreadable";}
var metadata={url:String(location.href).slice(0,4096),title:String(document.title).slice(0,512)};
if(withheld)return JSON.stringify({value_withheld:withheld,url:metadata.url,title:metadata.title});
function editableWithheld(root){
  try{
    var walker=document.createTreeWalker(root,NodeFilter.SHOW_ALL),node,seen=0;
    while((node=walker.nextNode())){
      if(++seen>` + strconv.Itoa(nativeEditableDescendantBudget) + `)return "unreadable";
      if(node.nodeType!==1)continue;
      var inner=fieldWithheld(node);
      if(inner)return inner;
      var kind=String(node.localName||"");
      if(kind==="input"||kind==="textarea"||kind==="select")return "unreadable";
    }
    return "";
  }catch(_){return "unreadable";}
}
if(!(el.localName==="input"||el.localName==="textarea"||el.localName==="select")&&el.isContentEditable){
  var inside=editableWithheld(el);
  if(inside)return JSON.stringify({value_withheld:inside,url:metadata.url,title:metadata.title});
}
function targetShownText(node){
  var tag=String(node.localName||""),text;
  if(tag==="input"||tag==="textarea"||tag==="select")text=node.value;
  else if(node.isContentEditable)text=node.textContent;
  else text=node.value;
  return text==null?"":String(text);
}
var value=targetShownText(el);
return JSON.stringify({value:value.slice(0,20000),truncated:value.length>20000,url:metadata.url,title:metadata.title});})()`
}

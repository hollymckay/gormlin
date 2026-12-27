package dom

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/jeffpierce/gormlin/internal/seam"
)

const MaxFillBytes = 131072

func NormalizeFillText(text string) string {
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
}

// NativeFillField accepts only the renderer task's exact wire replies, never page diagnostics.
func NativeFillField(ctx context.Context, eval NativeEvaluator, expected seam.BrowserReadContext, selector, text string) string {
	if !expected.Valid() || eval == nil {
		return "stale_context"
	}
	if len(selector) > nativeMaxSelector || !utf8.ValidString(selector) {
		return "bad_selector"
	}
	if len(text) > MaxFillBytes || !utf8.ValidString(text) {
		return "too_large"
	}
	text = NormalizeFillText(text)
	sel, _ := json.Marshal(selector)
	data, _ := json.Marshal(text)
	expression := fillScript + string(sel) + "," + string(data) + ")"
	if len(utf16.Encode([]rune(expression))) > 1048576 {
		return "too_large"
	}
	pin := expected
	raw, actual, err := eval(ctx, &pin, expression)
	if err != nil {
		var native interface{ ReadErrorCode() string }
		if errors.As(err, &native) && native.ReadErrorCode() == "stale_context" {
			return "stale_context"
		}
		return "unconfirmed"
	}
	if actual != expected {
		return "unconfirmed"
	}
	length := strconv.Itoa(len(utf16.Encode([]rune(text))))
	for _, code := range []string{"placed", "changed_by_page", "bad_selector", "not_found", "not_text_field", "disabled", "read_only", "value_rejected"} {
		if raw == `{"code":"`+code+`","length":`+length+`}` {
			return code
		}
	}
	return "unconfirmed"
}

const fillScript = `(function(selector,text){
 function reply(code){return JSON.stringify({code:code,length:text.length});}
 var el;
 try{el=document.querySelector(selector);}catch(_){return reply("bad_selector");}
 if(!el)return reply("not_found");
 var proto;
 if(el instanceof HTMLTextAreaElement)proto=HTMLTextAreaElement.prototype;
 else if(el instanceof HTMLInputElement && /^(text|search|url|tel|email|password)$/.test(el.type))proto=HTMLInputElement.prototype;
 else return reply("not_text_field");
 if(el.matches(":disabled"))return reply("disabled");
 if(el.readOnly)return reply("read_only");
 var value=Object.getOwnPropertyDescriptor(proto,"value"),old=value.get.call(el);
 value.set.call(el,text);
 if(value.get.call(el)!==text){value.set.call(el,old);return reply("value_rejected");}
 el[Symbol.for("gormlin.filled")]=true;
 el.dispatchEvent(new Event("input",{bubbles:true}));
 el.dispatchEvent(new Event("change",{bubbles:true}));
 return reply(value.get.call(el)===text?"placed":"changed_by_page");
})(`

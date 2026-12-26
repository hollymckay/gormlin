package systemone

import (
	"encoding/json"

	"fmt"
	"io"
	"net/http"

	"strconv"
	"strings"
	"sync"
)

// fakeOllama answers the four endpoints the client reads, with the shapes a
// live Ollama 0.40.4 returned on 2026-11-05. Each /v1/systemone request
// carries one question; replies[id] answers it (reply when absent), and
// bodies[id] records what was sent.
type fakeOllama struct {
	version, digest, reply string
	// smallDigest, when set, puts the 0.8B in /api/tags; vram is the 4B's
	// size_vram in /api/ps (-1: fully in GPU memory); smallVRAM likewise for the
	// 0.8B when smallLoaded.
	smallDigest string
	vram        int64
	smallLoaded bool
	smallVRAM   int64
	unloaded    []string
	// other is a non-decision model resident in /api/ps (empty: none), with its size_vram.
	other     string
	otherVRAM int64
	replies   map[string]string
	status    int
	mu        sync.Mutex
	bodies    map[string]map[string]any
}

const fakeBigSize, fakeSmallSize = 3756680806, 1251580313

func (f *fakeOllama) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/version":
		_, _ = io.WriteString(w, `{"version":"`+f.version+`"}`)
	case "/api/tags", "/api/ps":
		ps := r.URL.Path == "/api/ps"
		var list []string
		if !ps {
			list = append(list, `{"name":"kev:0.8b-q8_0","model":"kev:0.8b-q8_0","digest":"a2f4"}`)
		}
		vram := f.vram
		if vram < 0 {
			vram = fakeBigSize
		}
		if f.digest != "" {
			list = append(list, `{"name":"jeffrpierce/gormlin-router:4b-q4_k_m","model":"jeffrpierce/gormlin-router:4b-q4_k_m","digest":"`+f.digest+`","size":`+strconv.Itoa(fakeBigSize)+`,"size_vram":`+strconv.FormatInt(vram, 10)+`}`)
		}
		if f.smallDigest != "" && (!ps || f.smallLoaded) {
			list = append(list, `{"name":"jeffrpierce/gormlin-router:0.8b-q8_0","model":"jeffrpierce/gormlin-router:0.8b-q8_0","digest":"`+f.smallDigest+`","size":`+strconv.Itoa(fakeSmallSize)+`,"size_vram":`+strconv.FormatInt(f.smallVRAM, 10)+`}`)
		}
		if ps && f.other != "" {
			list = append(list, `{"name":"`+f.other+`","model":"`+f.other+`","digest":"e5e5","size":639150858,"size_vram":`+strconv.FormatInt(f.otherVRAM, 10)+`}`)
		}
		_, _ = io.WriteString(w, `{"models":[`+strings.Join(list, ",")+`]}`)
	case "/api/generate":
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		f.mu.Lock()
		f.unloaded = append(f.unloaded, fmt.Sprint(body["model"]))
		f.mu.Unlock()
		_, _ = io.WriteString(w, `{}`)
	case "/v1/systemone":
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		questions, _ := body["questions"].(map[string]any)
		id := ""
		for key := range questions {
			id += key
		}
		f.mu.Lock()
		if f.bodies == nil {
			f.bodies = map[string]map[string]any{}
		}
		f.bodies[id] = body
		f.mu.Unlock()
		reply, ok := f.replies[id]
		if !ok {
			reply = f.reply
		}
		w.WriteHeader(f.status)
		_, _ = io.WriteString(w, reply)
	default:
		http.NotFound(w, r)
	}
}

const pinnedHex = "4d344df00d1db104bc64962e6ef11fdb2218491aa993931dc93b622634a680d5"

// The tier reply below is Tev1's live answer to the project lead's remark "This will either
// blow up spectacularly, or be AMAZING." (2026-11-05 20:49): level 2 alone.
const remarkTier = `{"model":"jeffrpierce/gormlin-router:4b-q4_k_m","answers":{"tier":{"type":"score","score":2.2,"legend":{},"probabilities":{"0":0.018,"1":0.05,"2":0.644,"3":0.288},"confidence":0.64}}}`

// effortReply is a score answer over the four efforts, high the most likely.
const effortReply = `{"model":"jeffrpierce/gormlin-router:4b-q4_k_m","answers":{"effort":{"type":"score","score":2.1,"probabilities":{"0":0.07,"1":0.37,"2":0.4,"3":0.16},"confidence":0.4}}}`

func workReply(p string) string {
	return `{"model":"jeffrpierce/gormlin-router:4b-q4_k_m","answers":{"work":{"type":"noul","noul":` + p + `}},"usage":{"input_tokens":148,"output_tokens":0}}`
}

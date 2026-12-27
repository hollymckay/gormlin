//go:build windows || darwin || linux

package cef

// agent_downloads_native.go covers native download callbacks.

/*
extern void shim_agent_download_continue(void* callback, const unsigned short* path, int len);
extern void shim_agent_download_cancel(void* callback);
extern void shim_agent_download_release(void* callback);
extern int shim_agent_download_folder(int handle, const unsigned short* dir, int len);
*/
import "C"

import (
	"runtime"
	"sync"
	"unsafe"
)

// agentDownloadPathMax and agentDownloadTextMax bound, in UTF-16 units, what is copied from the engine; a cut path is not ours.
const agentDownloadPathMax, agentDownloadTextMax = 4096, 1024

// agentDownloadTables holds each Host's table.
var agentDownloadTables sync.Map

func (h *Host) agentDownloadTable() *agentDownloads {
	if t, ok := agentDownloadTables.Load(h); ok {
		return t.(*agentDownloads)
	}
	t, _ := agentDownloadTables.LoadOrStore(h, newAgentDownloads(h))
	return t.(*agentDownloads)
}

// agentDownloadPage is the table and key of a callback's page; an unknown host gets an empty table, which refuses.
func agentDownloadPage(epoch, token C.ulonglong, handle C.int) (*agentDownloads, BrowserKey) {
	key := BrowserKey{uint64(epoch), uint64(token), Handle(handle)}
	if owner, ok := nativeHosts.Load(key.epoch); ok {
		return owner.(*Host).agentDownloadTable(), key
	}
	return newAgentDownloads(nil), key
}

type nativeDownloadTarget struct{ callback unsafe.Pointer }

func (c nativeDownloadTarget) Continue(path string) {
	u := utf16Units(path)
	C.shim_agent_download_continue(c.callback, u16ptr(u), C.int(len(u)))
	runtime.KeepAlive(u)
}

func (c nativeDownloadTarget) Release() { C.shim_agent_download_release(c.callback) }

type nativeDownloadItem struct{ callback unsafe.Pointer }

func (c nativeDownloadItem) Cancel()  { C.shim_agent_download_cancel(c.callback) }
func (c nativeDownloadItem) Release() { C.shim_agent_download_release(c.callback) }

//export goCefAgentDownloadBefore
func goCefAgentDownloadBefore(epoch, token C.ulonglong, handle C.int, id C.uint, name *C.ushort, nameLen C.int,
	mime *C.ushort, mimeLen C.int, total C.longlong, interrupted C.int, callback unsafe.Pointer) C.int {
	t, page := agentDownloadPage(epoch, token, handle)
	return boolInt(t.before(page, uint32(id), decodeUTF16(name, min(nameLen, agentDownloadTextMax)),
		decodeUTF16(mime, min(mimeLen, agentDownloadTextMax)), int64(total), interrupted != 0, nativeDownloadTarget{callback}))
}

//export goCefAgentDownloadAllowed
func goCefAgentDownloadAllowed(epoch, token C.ulonglong, handle C.int) C.int {
	t, page := agentDownloadPage(epoch, token, handle)
	return boolInt(t.allowed(page))
}

//export goCefAgentDownloadUpdate
func goCefAgentDownloadUpdate(epoch, token C.ulonglong, handle C.int, id C.uint, complete, stopped, interrupted C.int,
	path *C.ushort, pathLen C.int, received, total C.longlong, callback unsafe.Pointer) {
	t, page := agentDownloadPage(epoch, token, handle)
	t.update(page, uint32(id), agentDownloadStatus{complete: complete != 0, stopped: stopped != 0, interrupted: interrupted != 0,
		path: decodeUTF16(path, min(pathLen, agentDownloadPathMax)), received: int64(received), total: int64(total)},
		nativeDownloadItem{callback})
}

//export goCefAgentDownloadClosed
func goCefAgentDownloadClosed(epoch, token C.ulonglong, handle C.int) {
	t, page := agentDownloadPage(epoch, token, handle)
	t.close(page)
}

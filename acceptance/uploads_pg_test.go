package acceptance

import (
	"bytes"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// sendInParts sends data the way the questionnaire page does and answers the last reply.
func (k *kit) sendInParts(send, name string, data []byte) coretest.Resp {
	k.t.Helper()
	base := "/api/sends/" + send + "/uploads/parts"
	r := k.do(coretest.ClientRole, "POST", base, k.Open, map[string]any{"question_id": "papers", "file_name": name, "size_bytes": len(data)})
	if r.Code != http.StatusCreated {
		return r
	}
	id, size := k.str(r, "upload_id"), int(r.JSON["part_size_bytes"].(float64))
	for off := 0; off < len(data); off += size {
		if r = k.do(coretest.ClientRole, "POST", base+"/"+id+"?offset="+strconv.Itoa(off), k.Open, data[off:min(off+size, len(data))]); r.Code != http.StatusOK {
			return r
		}
	}
	return k.do(coretest.ClientRole, "POST", base+"/"+id+"/finish", k.Open, map[string]any{})
}

// Every type a firm lists goes through, as what it really is, and nothing else does.
func TestUploadTypesTheFirmLists(t *testing.T) {
	k := installed(t)
	k.firm()
	k.setSetting("upload_types", "pdf, docx, doc, odt, txt, jpg, jpeg, png, heic, gif, mp4, wmv, xlsx, xls, zip, ics, dat")
	send := k.sendForm("", k.Open, k.ClientContact)
	zip, ole, ftyp := "PK\x03\x04rest", "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1rest", "\x00\x00\x00\x18ftypheic"
	for ext, head := range map[string]string{
		"pdf": "%PDF-1.4\n", "docx": zip, "doc": ole, "odt": zip, "txt": "Sample notes", "jpg": "\xff\xd8\xff\xe0", "jpeg": "\xff\xd8\xff\xe0",
		"png": "\x89PNG\r\n\x1a\n", "heic": ftyp, "gif": "GIF89a", "mp4": ftyp, "wmv": "\x30\x26\xb2\x75\x8e\x66", "xlsx": zip, "xls": ole, "zip": zip,
		"ics": "BEGIN:VCALENDAR", "dat": "\x00\x01\x02 anything",
	} {
		up := k.sendInParts(send, "Sample."+strings.ToUpper(ext), []byte(head))
		if up.Code != http.StatusCreated {
			t.Errorf("%s refused: %d %s", ext, up.Code, up.Body)
			continue
		}
		file := k.Admin.Must(200, "GET", "/api/v1/files/"+k.str(up, "file_id"), nil)
		if file.JSON["matter_id"] != k.Open || file.JSON["shared_with_client"] != true {
			t.Errorf("%s: %s", ext, file.Body)
		}
		if r := k.sendInParts(send, "Sample."+ext, []byte("MZ\x90\x00program")); r.Code != 422 {
			t.Errorf("a program named .%s was taken: %d %s", ext, r.Code, r.Body)
		}
	}
	for _, name := range []string{"sample.exe", "sample.html", "sample", "sample.svg"} {
		if r := k.sendInParts(send, name, []byte("anything")); r.Code != 422 || !strings.Contains(r.Body, "The firm doesn't take this type of file. It takes pdf, docx") {
			t.Errorf("%s: %d %s", name, r.Code, r.Body)
		}
	}
	if r := k.sendInParts(send, "picture.png", []byte("%PDF-1.4")); r.Code != 422 {
		t.Errorf("a renamed file was taken: %d %s", r.Code, r.Body)
	}
}

// A file larger than one part arrives whole. The firm's limit and the core's both hold.
func TestUploadInParts(t *testing.T) {
	k := installed(t)
	k.firm()
	k.Admin.Must(200, "PATCH", "/api/v1/settings/files.upload_chunk_bytes", map[string]any{"value": 1 << 20})
	k.setSetting("upload_size_mb", "5000")
	send := k.sendForm("", k.Open, k.ClientContact)
	data := append([]byte("%PDF-1.4\n"), bytes.Repeat([]byte("0123456789abcdef"), 200_000)...)
	up := k.want(k.sendInParts(send, "large.pdf", data), http.StatusCreated)
	file := k.Admin.Must(200, "GET", "/api/v1/files/"+k.str(up, "file_id"), nil)
	got := k.Admin.Must(200, "GET", "/api/v1/files/"+k.str(up, "file_id")+"/versions/"+k.str(file, "current_version_id")+"/download", nil)
	if got.Body != string(data) {
		t.Fatalf("the stored file has %d bytes, want %d", len(got.Body), len(data))
	}
	base := "/api/sends/" + send + "/uploads/parts"
	start := func(size int) coretest.Resp {
		return k.do(coretest.ClientRole, "POST", base, k.Open, map[string]any{"question_id": "papers", "file_name": "big.pdf", "size_bytes": size})
	}
	// 5000 MB is over the core's own 2 GB limit, and says so before any byte is sent.
	if r := start(3 << 30); r.Code != http.StatusRequestEntityTooLarge || !strings.Contains(r.Body, "larger than the firm takes") {
		t.Fatal(r.Code, r.Body)
	}
	k.Admin.Must(200, "PATCH", "/api/v1/settings/files.max_upload_bytes", map[string]any{"value": 6 << 30})
	r := k.want(start(3<<30), http.StatusCreated)
	id := k.str(r, "upload_id")
	if r := k.do(coretest.ClientRole, "POST", base+"/"+id+"/finish", k.Open, map[string]any{}); r.Code != http.StatusConflict {
		t.Fatal("finished without the bytes", r.Code, r.Body)
	}
	if r := k.do(coretest.ClientRole, "POST", base+"/"+id+"?offset=10", k.Open, []byte("x")); r.Code != http.StatusConflict {
		t.Fatal("took a part out of order", r.Code, r.Body)
	}
	if r := k.do(coretest.Staff, "POST", base+"/"+id+"?offset=0", k.Open, []byte("%PDF-1.4")); r.Code != http.StatusNotFound {
		t.Fatal("someone else added to the client's upload", r.Code, r.Body)
	}
	k.setSetting("upload_size_mb", "1")
	if r := start(2 << 20); r.Code != http.StatusRequestEntityTooLarge {
		t.Fatal(r.Code, r.Body)
	}
}

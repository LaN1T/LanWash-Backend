package httpapi_test

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"sync"
	"testing"
)

func uploadStatus(e *env, kind, token string) int {
	var payload bytes.Buffer
	writer := multipart.NewWriter(&payload)
	_ = writer.WriteField("kind", kind)
	part, _ := writer.CreateFormFile("file", "photo.png")
	_, _ = part.Write([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00"))
	contentType := writer.FormDataContentType()
	_ = writer.Close()
	req, _ := http.NewRequest(http.MethodPost, e.url+"/v1/media", bytes.NewReader(payload.Bytes()))
	req.Header.Set("Content-Type", contentType)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0
	}
	response.Body.Close()
	return response.StatusCode
}

func TestMediaUploadQuotaIsAtomic(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()
	for index := 0; index < 99; index++ {
		e.upload("receipt", w.client)
	}
	const concurrent = 20
	start := make(chan struct{})
	statuses := make(chan int, concurrent)
	var requests sync.WaitGroup
	for index := 0; index < concurrent; index++ {
		requests.Add(1)
		go func() {
			defer requests.Done()
			<-start
			statuses <- uploadStatus(e, "receipt", w.client)
		}()
	}
	close(start)
	requests.Wait()
	close(statuses)
	accepted := 0
	for status := range statuses {
		if status == http.StatusCreated {
			accepted++
		}
	}
	if accepted > 1 {
		t.Fatalf("quota exceeded by concurrent uploads: accepted=%d", accepted)
	}
	var total int
	clientID := e.snapshot(w.client).Users[0].ID
	if err := e.pool.QueryRow(context.Background(), "select count(*) from media where uploader_id = $1", clientID).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total > 100 {
		t.Fatalf("daily quota exceeded: accepted=%d total=%d", accepted, total)
	}
}

func TestReceiptMediaRequiresClientRole(t *testing.T) {
	e := setup(t, testGateway)
	w := e.onboard()
	for name, token := range map[string]string{"owner": w.owner, "employee": w.employee, "admin": w.admin} {
		if code := uploadStatus(e, "receipt", token); code != http.StatusForbidden {
			t.Fatalf("%s uploaded receipt media: HTTP %d", name, code)
		}
	}
	if code := uploadStatus(e, "receipt", w.client); code != http.StatusCreated {
		t.Fatalf("client receipt upload failed: HTTP %d", code)
	}
}

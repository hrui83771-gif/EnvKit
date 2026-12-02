package main

import (
	"net/http/httptest"
	"testing"
)

// 临时验收测试：/pet/ 前缀路由必须能取到 HTML 里引用的每一张图。
// 上一版就是漏登记 6 张导致 exe 里桌宠全空白，这里把清单钉死。
func TestPetAssetAllReferenced(t *testing.T) {
	names := []string{
		"fish-frames.webp", "fish-side.webp", "fish-side-b.webp", "fish-back.webp",
		"whale-front.webp", "whale-side.webp", "whale-back.webp",
		"fish-sleep.webp", "whale-sleep.webp",
		"whale-face-8.webp", "avatar-fish.webp",
	}
	for _, n := range names {
		req := httptest.NewRequest("GET", "/pet/"+n, nil)
		w := httptest.NewRecorder()
		handlePetAsset(w, req)
		if w.Code != 200 {
			t.Fatalf("%s -> %d", n, w.Code)
		}
		if w.Body.Len() == 0 {
			t.Fatalf("%s -> empty body", n)
		}
		if ct := w.Header().Get("Content-Type"); ct != "image/webp" {
			t.Fatalf("%s -> content-type %q", n, ct)
		}
		t.Logf("%-20s %7d B", n, w.Body.Len())
	}

	bad := []string{"/pet/", "/pet/main.go", "/pet/../main.go", "/pet/a/b.webp", "/pet/x.png", "/pet/whale-front.webp/"}
	for _, p := range bad {
		req := httptest.NewRequest("GET", p, nil)
		w := httptest.NewRecorder()
		handlePetAsset(w, req)
		if w.Code != 404 {
			t.Fatalf("%s should be 404, got %d", p, w.Code)
		}
	}
}

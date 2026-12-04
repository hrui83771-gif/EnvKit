package main

import (
	"net/http/httptest"
	"regexp"
	"sort"
	"testing"
)

// /pet/ 路由必须能取到页面里引用的每一张图。清单从 embed 的页面里派生，不写死：
// 写死的清单在拆解台新增引用时不会跟着长，测试照样全绿，exe 里却 404
// （v4.0 就是这么漏掉 6 张的）。
//
// 正则抓的是**裸文件名**而不是 `pet/xxx.webp`：拆解台的引用全是 `'pet/' + src`
// 拼出来的，src 只有裸名。抓完整路径会一条都匹配不到 —— 上一版就是这么假绿的：
// 39 张全绿，其实全部来自 index.html，拆解台的引用一条都没验到。
var petRefRe = regexp.MustCompile(`([A-Za-z0-9._-]+\.webp)`)

func TestPetAssetAllReferenced(t *testing.T) {
	seen := map[string]bool{}
	for _, src := range []string{docsHTML, indexHTML} {
		for _, m := range petRefRe.FindAllStringSubmatch(src, -1) {
			seen[m[1]] = true
		}
	}
	// 派生不出任何引用 = 正则或 embed 坏了，此时「全部 200」会恒真。
	if len(seen) == 0 {
		t.Fatal("no .webp references derived from embedded HTML")
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)

	for _, n := range names {
		req := httptest.NewRequest("GET", "/pet/"+n, nil)
		w := httptest.NewRecorder()
		handlePetAsset(w, req)
		if w.Code != 200 {
			t.Fatalf("%s -> %d (page references a pet asset that does not exist under /pet/)", n, w.Code)
		}
		if w.Body.Len() == 0 {
			t.Fatalf("%s -> empty body", n)
		}
		if ct := w.Header().Get("Content-Type"); ct != "image/webp" {
			t.Fatalf("%s -> content-type %q", n, ct)
		}
	}
	t.Logf("%d referenced pet assets all served", len(names))

	// 拆解台引用必须真的进了清单：只验 index.html 的话这条会红。
	for _, must := range []string{"fish-frames.webp", "whale-face-8.webp", "whale-swing-reject-a.webp"} {
		if !seen[must] {
			t.Fatalf("%s not covered by the derived list - bench references are not being verified", must)
		}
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

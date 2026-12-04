# 第三方资源声明（Third-Party Notices）

本文件随 EnvKit 一同分发，用于满足所使用第三方开源资源的许可声明义务。

## 大肥鱼桌宠形象与台词

- **形象来源**（v4.0 起）：一形态八帧表情、侧身 / 背面、二形态整身与八格头像，
  均为以原形象为基准重新绘制（AI 生成）后做透明底处理的自有素材，
  存于 `web/pet/`，经 `//go:embed` 打包进 exe，不再内嵌 base64。
  v5.1 追加的十帧同属这一批：入睡两拍（`*-yawn` 打哈欠、`*-dozesit` 坐地犯困）、
  唤醒迷糊（`*-groggy` 半睁）、待机读书（`*-read` / `*-flip`），两形态各五张。
  v4.0 之前内嵌的 `dafeiyu-pet` 三视图已不再随包分发。
- **台词与交互行为来源**：<https://github.com/1190fasheqi/dafeiyu-pet>
- **作品**：「鲸鱼娘 · 大肥鱼」透明桌面宠物（DeepSeek V4 Pro 社区二创形象）
- **许可**：MIT License（全文见下文）
- **版权**：Copyright (c) 2026 dafeiyu-pet 作者及贡献者

### 使用内容

| 内容 | 来源文件 | 在本项目中的位置 |
|---|---|---|
| 桌宠形象（一形态八帧 / 侧身 / 背面 / 二形态立绘与八格头像 / 入睡两拍 / 唤醒半睁 / 读书两拍） | 本项目重绘，源图见 `.gotmp/pet-src/`（不随仓库分发） | `web/pet/*.webp`，由 `main.go` 的 `//go:embed` 打包，`/pet/` 路由输出；`#pet-img` 为 4×2 表情 sprite，切格见 `app.css`「桌宠表情帧」 |
| 台词池（5 类） | `桌宠.py` 中 `LINES` / `REACT_LINES` / `INNER_LINES` / `DRAG_LINES` / `FOOD_LINES` 精选 | `web/index.html` 中 `FISH_LINES` / `FISH_REACT` / `FISH_INNER` / `FISH_DRAG` / `FISH_FOOD`，按本项目语境译为中英双语（英文见 `tools/i18n_en.json`） |
| 交互行为设计 | `桌宠.py`（`TICK_INTERVAL` 定时器、`SIZE_LEVELS`、三种模式 wander / follow / still、拖拽侧面朝向、双击投喂、呼吸 / 摇摆 / 跳跃 / 拉伸动画） | 以行为规格为参考，在 `web/index.html` 的桌宠模块中用 DOM + CSS 重写实现（非逐行移植） |

**已剔除的内容**：原仓库 `INNER_LINES` 中语气粗俗的条目、以及「彩虹模式」彩蛋，本项目均未采用。喂食共 5 种食物，与原仓库一致；连击 15 次的彩蛋改为「鲸式喷水」，与原仓库的彩虹模式不同。

桌宠的其余交互逻辑（与 AI 抽屉联动、拖入 `.sql` 触发备份流程、进度环、确认徽标、AI 对话、天气、系统监控等）为本项目自研，与上述仓库的实现无关。

该形象为 DeepSeek 社区二创作品，与本项目及 FISCO-BCOS、WeBASE 等组件无任何隶属或背书关系。

### MIT License

```
MIT License

Copyright (c) 2026

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

> 说明：MIT 的唯一义务就是**保留上述版权声明与许可文本**——本项目通过本文件及随附分发履行，无需公开修改后的源码，也不限制商用。除本条目列明的资源外，EnvKit 依赖的其余组件（Go、Node.js、MySQL、FISCO-BCOS、WeBASE 等）的版权与许可归各自权利方所有，见 README「免责声明」。

## 前端内置库：marked / highlight.js / vConsole

AI 回复的 Markdown 渲染与代码高亮，以及手机端的调试控制台，由下面三个库完成。三者都是上游发布产物，原样内嵌（`go:embed`），未作修改，也不经由任何外网 CDN 加载——手机端 vConsole 仅在访问地址带 `?debug` 时，由页面动态请求同域文件 `/vendor/vconsole.min.js`。

| 资源 | 版本 | 许可 | 在本项目中的位置 |
|---|---|---|---|
| marked | 12.0.2 | MIT | `web/vendor/marked.min.js` |
| highlight.js | 11.9.0 | BSD-3-Clause | `web/vendor/highlight.min.js` |
| vConsole | 3.15.1 | MIT | `web/vendor/vconsole.min.js` |

## AI 输出净化兜底：DOMPurify

`marked` 默认允许原始 HTML 通过，AI 回答与工具返回（远程日志行、配置文件内容、
被控主机响应）都会走 `aiMd()` → `innerHTML` 这一条链路，而页面同源里放着 API 令牌。
`60-ai.js` 的 `aiSanitizeHtml` 已按 `AI_MD_OK` 白名单做逐节点清洗；DOMPurify 在其后
再跑一遍，用于兜住手工遍历难以穷举的解析变形（mXSS 等）。两者白名单口径一致，
DOMPurify 不改变业务语义，只在自研白名单之后追加一道保险。

| 资源 | 版本 | 许可 | 在本项目中的位置 | SHA256 |
|---|---|---|---|---|
| DOMPurify（`purify.min.js`） | 3.2.6 | Apache-2.0 或 MPL-2.0（双许可，任选其一） | `web/vendor/purify.min.js` | `89e1fa7647cb495370d3a997ace4387f5d15d9f4c5af12352c53daa400956287` |

### Apache License 2.0 与 MPL-2.0（DOMPurify）

Copyright (c) Cure53 and other contributors.

DOMPurify 以 Apache License 2.0 与 Mozilla Public License 2.0 双许可发布，
使用者可任选其一。许可全文见：

- Apache License 2.0：<https://www.apache.org/licenses/LICENSE-2.0>
- Mozilla Public License 2.0：<https://mozilla.org/MPL/2.0/>

本项目按 Apache License 2.0 使用该产物，文件内容未经修改（`tiny` 之外的标准构建）。


### MIT License（marked）

Copyright (c) 2018+, MarkedJS (<https://github.com/markedjs/marked>)
Copyright (c) 2011-2018, Christopher Jeffrey (<https://github.com/chjj/>)

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.

### BSD-3-Clause License（highlight.js）

Copyright (c) 2006, Ivan Sagalaev. All rights reserved.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are met:

1. Redistributions of source code must retain the above copyright notice, this
   list of conditions and the following disclaimer.
2. Redistributions in binary form must reproduce the above copyright notice,
   this list of conditions and the following disclaimer in the documentation
   and/or other materials provided with the distribution.
3. Neither the name of the copyright holder nor the names of its contributors
   may be used to endorse or promote products derived from this software
   without specific prior written permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS "AS IS"
AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE
IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE ARE
DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT HOLDER OR CONTRIBUTORS BE LIABLE
FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR CONSEQUENTIAL
DAMAGES (INCLUDING, BUT NOT LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR
SERVICES; LOSS OF USE, DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER
CAUSED AND ON ANY THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY,
OR TORT (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.

### MIT License（vConsole）

Copyright (C) 2017 THL A29 Limited, a Tencent company. All rights reserved.

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.

> `vconsole.min.js` 由上游 bundle 构建，内含 core-js 的 polyfill 代码
> （MIT，Copyright © 2014-2022 Denis Pushkarev）。该部分随 `vconsole.min.js`
> 原样分发，未作修改。

## Go 依赖：golang.org/x/sync

`verify_environment` 的链端探针并发使用 `golang.org/x/sync/errgroup`。

- **许可**：BSD-3-Clause，Copyright 2009 The Go Authors（条款同上）。

## PDF 解析：github.com/ledongthuc/pdf

拖进 AI 对话区的 `.pdf` 由它抽取文字层（`ai_extract.go` 的 `aiExtractPDF`）。

- **许可**：BSD-3-Clause，Copyright (c) 2009 The Go Authors（该库是 `rsc.io/pdf` 的
  持续维护分支，沿用原始版权声明；条款全文见上文「BSD-3-Clause License（highlight.js）」）
- **位置**：编译进 `EnvKit.exe`（Go 模块依赖，纯 Go 实现，无 cgo）
- **无额外传递依赖**：`go.sum` 里只有它自己
- **说明**：仅用于**读取**文字层。扫描件（整页为图片、无文字层）抽不出内容，
  此时 EnvKit 会明确提示改用页面截图；加密 PDF 需先在阅读器里另存为不加密副本。
  本库不执行 PDF 内的任何脚本或动作。

## 托盘库：github.com/getlantern/systray

托盘图标与右键菜单（打开控制台 / 程序配置 / 打开日志目录 / 隐藏窗口到托盘 / 退出）。

- **许可**：Apache License 2.0，全文见仓库内 `LICENSES/Apache-2.0.txt`
- **位置**：编译进 `EnvKit.exe`（Go 模块依赖），经 `internal/platform/tray_windows.go` 调用
- **版权**：Copyright 2014 The go-systray Authors
- **传递依赖**：`getlantern/context`、`getlantern/errors`、`getlantern/golog`、
  `getlantern/hex`、`getlantern/hidden`、`getlantern/ops`、`oxtoacart/bpool` 均为
  Apache-2.0；`go-stack/stack` 为 MIT。

## 首次引导 / 产品导览：Swiper / Anime.js / driver.js

首次运行的品牌片头与 8 屏产品导览、以及收尾衔接的 4 步操作教学，由下面三个库完成。三者都是上游官方 UMD / IIFE 发布产物，**原样内嵌、未作任何修改**，走 `go:embed` + 同域 `/vendor/…` 路由加载，不经由任何外网 CDN；页面 CSP `default-src 'self'` 保持不变。锁版本后记录的 SHA256 见下表，升级时须重跑前端全门禁。

| 资源 | 版本 | 许可 | 在本项目中的位置 | SHA256 |
|---|---|---|---|---|
| Swiper（`swiper-bundle.min.js`） | 12.2.0 | MIT | `web/vendor/swiper-bundle.min.js` | `1e313555b04cb9b5273b7a817158708a05f58e18f91d97a4239dab6f68d23c4a` |
| Swiper（`swiper-bundle.min.css`） | 12.2.0 | MIT | `web/vendor/swiper-bundle.min.css` | `95482d9f6501bcbcb3fb9309e776cf547d3553ed4dbb95c595223cf876277684` |
| Anime.js UMD bundle | 4.5.0 | MIT | `web/vendor/anime.umd.min.js` | `8d5b3a58a1f64023a04a4cedeef135a2263b18da04b35177ac13438a0bad033b` |
| driver.js IIFE | 1.10.2 | MIT | `web/vendor/driver.js.iife.js` | `541520f33f84cc5cf6696b421f705cc9efe2d72656b3b5cd7f72c22e6d7e17c0` |
| driver.js 样式 | 1.10.2 | MIT | `web/vendor/driver.css` | `ff1934a5a7ef3f50deb9266ba8945b3eb407ee10b97da12feda4b7c10055bf12` |

> 三者 CSS 均为 `.swiper*` / `.driver*` 前缀类名，不含全局 reset 或元素级规则；引入前已核对，不会污染主界面样式。

### MIT License（Swiper）

Copyright (c) 2019 Vladimir Kharlampidi

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.

### MIT License（Anime.js）

Copyright (c) 2025 Julian Garnier

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.

### MIT License（driver.js）

Copyright (c) Kamran Ahmed

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.

## 真实数据可视化：auto-animate / diff2html / jsdiff / hotkeys-js

这四个库只做「把真实发生的数据变化显示出来」：列表增删重排的 FLIP 过渡、配置导入前的逐行差异、Ctrl+K 快捷键绑定。它们不读写任何数据、不发起任何新请求，页面 CSP `default-src 'self'` 保持不变。

| 资源 | 版本 | 许可 | 在本项目中的位置 | SHA256 |
|---|---|---|---|---|
| auto-animate（IIFE 包装版） | 0.9.0 | MIT | `web/vendor/auto-animate.iife.js` | `3c57ef27c7ea3dbb1914ceb2af18a1c40d58843953aa7a819fa9e13eab40815a` |
| diff2html core bundle | 3.4.48 | MIT | `web/vendor/diff2html.min.js` | `c59a1ab80bc913ae5db094d0a4274b56bf9a94245f30819be071075ae298580b` |
| diff2html 样式 | 3.4.48 | MIT | `web/vendor/diff2html.min.css` | `20c04ae15359a748afc1e7d29f9d5bb3076cae19341e83132dcd86a851c50578` |
| jsdiff UMD bundle | 8.0.2 | BSD-3-Clause | `web/vendor/diff.min.js` | `2e3facdfe5f153e030fb8e93069d8a50912e70fd56c7b60712ee5d936ff22317` |
| hotkeys-js UMD bundle | 3.13.15 | MIT | `web/vendor/hotkeys.min.js` | `09fc336a3195d89052e65a46565b0cdb47aa1969c3093e9d639b8c7c25d09d40` |

> **与原样内嵌的区别**：auto-animate 上游 npm 只发 ESM（`index.min.js`），不能直接当普通 `<script>` 用。本项目把其末尾的 `export{...}` 换成 `window.*` 赋值、并整体包一层 IIFE，**逻辑字节未改动**，但该文件不是上游原样产物。其余四个均为上游 UMD/IIFE 发布产物，原样内嵌未修改。
>
> diff2html 选用的是 68 KB 的 core bundle（只把 unified diff 文本转成 HTML），**未**使用 1 MB 的 `diff2html-ui` bundle（内含 highlight.js 等，本项目已有 highlight.js）；差异文本由 jsdiff 在浏览器本地生成，不上传任何配置内容。

## 页内模糊搜索：fuzzysort

设置页搜索框与 Ctrl+K 命令面板共用同一套打分匹配：输入「代理」能命中「构建与网络」里的 HTTP 代理一行，输入「思考」能命中「推理强度」，不必记它在哪张卡里。匹配只在浏览器本地对已渲染的 DOM 文本打分，**不发请求、不上传任何配置内容**，页面 CSP `default-src 'self'` 保持不变。

| 资源 | 版本 | 许可 | 在本项目中的位置 | SHA256 |
|---|---|---|---|---|
| fuzzysort UMD bundle | 3.0.0 | MIT | `web/vendor/fuzzysort.min.js` | `57848b011172333ce091a263a851f0999b431d5e26a01d191caf5d17ed16f0a5` |

> **为什么是 3.0.0 而不是最新的 4.x**：4.x 已改为 ESM-only，不能直接当普通 `<script>` 用；3.0.0 的 `fuzzysort.min.js` 是上游 UMD 发布产物，原样内嵌未修改。

### MIT License（fuzzysort）

Copyright (c) 2018 Stephen Kamenar

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.

### MIT License（auto-animate）

Copyright 2022 FormKit Inc.

Permission is hereby granted, free of charge, to any person obtaining a copy of this software and associated documentation files (the "Software"), to deal in the Software without restriction, including without limitation the rights to use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of the Software, and to permit persons to whom the Software is furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.

### MIT License（diff2html）

Copyright 2014-2016 Rodrigo Fernandes https://rtfpessoa.github.io/

Permission is hereby granted, free of charge, to any person obtaining a copy of this software and associated documentation files (the "Software"), to deal in the Software without restriction, including without limitation the rights to use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of the Software, and to permit persons to whom the Software is furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.

### BSD-3-Clause License（jsdiff）

Copyright (c) 2009-2015, Kevin Decker <kpdecker@gmail.com>
All rights reserved.

Redistribution and use in source and binary forms, with or without modification, are permitted provided that the following conditions are met:

1. Redistributions of source code must retain the above copyright notice, this list of conditions and the following disclaimer.
2. Redistributions in binary form must reproduce the above copyright notice, this list of conditions and the following disclaimer in the documentation and/or other materials provided with the distribution.
3. Neither the name of the copyright holder nor the names of its contributors may be used to endorse or promote products derived from this software without specific prior written permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS "AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT HOLDER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE, DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.

### MIT License（hotkeys-js）

Copyright (c) 2015-present, Kenny Wong.
Copyright (c) 2011-2013 Thomas Fuchs (https://github.com/madrobby/keymaster)

Permission is hereby granted, free of charge, to any person obtaining a copy of this software and associated documentation files (the "Software"), to deal in the Software without restriction, including without limitation the rights to use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of the Software, and to permit persons to whom the Software is furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.

## 图标资源：Lucide（ISC）

界面的功能性图标（放大 / 还原 / 关闭 / 折叠箭头 / 勾叉 / 搜索 / 命令面板 / 桌宠菜单等 34 个）取自 `lucide-static` 0.468.0 的 SVG 图元，统一 24×24 网格、2px 描边、round 端点。**只取图元，不引入任何运行时依赖**；图元表在 `web/src/js/05-icons.js` 的 `EK_ICONS`，由 `ekIcon()` 包一层 `<svg>` 输出。桌宠形象与个人中心的头像预设是二创内容，不在替换范围内。

- **来源**：<https://github.com/lucide-icons/lucide>
- **许可**：ISC License（全文见下）

### ISC License（Lucide）

Copyright (c) for portions of Lucide are held by Cole Bemis 2013-2022 as part of Feather (MIT). All other copyright (c) for Lucide are held by Lucide Contributors 2022.

Permission to use, copy, modify, and/or distribute this software for any purpose with or without fee is hereby granted, provided that the above copyright notice and this permission notice appear in all copies.

THE SOFTWARE IS PROVIDED "AS IS" AND THE AUTHOR DISCLAIMS ALL WARRANTIES WITH REGARD TO THIS SOFTWARE INCLUDING ALL IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS. IN NO EVENT SHALL THE AUTHOR BE LIABLE FOR ANY SPECIAL, DIRECT, INDIRECT, OR CONSEQUENTIAL DAMAGES OR ANY DAMAGES WHATSOEVER RESULTING FROM LOSS OF USE, DATA, OR PROFITS, WHETHER IN AN ACTION OF CONTRACT, NEGLIGENCE OR OTHER TORTIOUS ACTION, ARISING OUT OF OR IN CONNECTION WITH THE USE OR PERFORMANCE OF THIS SOFTWARE.

## MCP 服务端：modelcontextprotocol/go-sdk

- **来源**：<https://github.com/modelcontextprotocol/go-sdk>
- **版本**：v0.8.0（Go 依赖，经 `go.mod` 引入，不做任何修改）
- **许可**：MIT License（全文见下）
- **在本项目中的位置**：`ai_mcp.go` —— 通过 `/api/mcp`（Streamable HTTP）把 EnvKit 的**只读**工具暴露给 MCP 客户端。写工具因没有确认卡环节而结构性不暴露（见该文件头注释）。

### MIT License（modelcontextprotocol/go-sdk）

Copyright (c) 2025 Go MCP SDK Authors

Permission is hereby granted, free of charge, to any person obtaining a copy of this software and associated documentation files (the "Software"), to deal in the Software without restriction, including without limitation the rights to use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of the Software, and to permit persons to whom the Software is furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.


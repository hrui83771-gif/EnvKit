# 桌宠动作交接（2026-12-04，v5.0 已提交）

给下一个接手的人/AI：这份只写"现在到哪了、什么不能再碰"。设计细节看 `docs/DESIGN-pet-interactions-2026-12-02.md`（已写到 13.10）。

## 一句话现状

两形态的待机动作（一形态变电饭锅、二形态荡秋千）**都已完成并以现有立绘为母版重画、已接入 `idleBehavior()` 在产品里真播**，v5.0 已提交（`2d55a09`，分支 `feat/4.0-contract`），exe 21,192,192 B，八条交互判据 ALL PASS。

## 已完成（可验收）

| 动作 | 拍数/时长 | 素材 |
| --- | --- | --- |
| 醒来 | 6 帧 7 拍 ≈5.0s | `fish/whale` 各自的 eyes/sit/rub/rise/stretch |
| 吃饭 | 5 拍 4.6s | 两形态各四张真帧（端碗/扒饭/抬头嚼/放碗擦嘴） |
| 二形态荡秋千 | 3 拍 5.4s | `whale-swing-1..3.webp` |
| 一形态变电饭锅 | 3 拍 5.4s | `fish-idle-rice1..3.webp` |

代码入口：

- `web/src/js/50-pet.js`：`IDLE_SEQS` + `petIdleSeq()`（通用节拍器）、`petEat()`、`armSleep/wake/finishWake`、`idleBehavior()`。
- `web/src/app.css`：`.pet-act` 显隐、`waking-*`、`eating.*`、`idle-swing`、`idle-rice`、关键帧 `petSwingIdle` / `petRiceIdle`。
- `web/src/index.tpl.html`：`#petSvg` 内所有 `pet-act` 帧的 x/y/w/h。

## 硬约束（用户明确否决过，别再犯）

1. **形象必须图生图**：所有新帧都要拿 `web/pet/` 里的成品立绘当参考图，提示词写"沿用参考图这张脸/这身衣服，只改姿势"。只用文字描述会生成第三个人。
2. 成年形态：正脸、长裙遮腿**不露大腿**（荡秋千那版有两帧裙摆掀开，已弃用）。
3. 萌系一形态：大头小身，不能画成成年比例。
4. 每拍 ≥0.9s、整段 ≥5s；不能靠缩放硬凑（6% 的缩放眼看不出来）。
5. 坐着不能比站着高（曾按容器铺满导致"坐着比站着高"）。
6. 不凭空造素材、不做第三形态、不加饥饿衰减、不加连点转圈。

## 归一化（下次裁帧直接照抄）

- **倾斜/遮挡的姿态帧**（秋千）：按**实体面积**归一，`scale = sqrt(目标面积/实际面积)`，输出统一 300×420、底对齐。脚本 `.gotmp/fit_area.py`。
- **人物 + 道具并排的帧**（电饭锅）：按**人物本体显示高**归一（264/272/278 设备像素），画布 280×300、脚底同一条地线，道具跟同比例缩。脚本 `.gotmp/fit_person.py`（分割人物/锅的自动逻辑不稳，实际是手给目标高）。
- 黑底素材用亮度键控（`.gotmp/fit_idle.py` 的 `key_black`）；浅底素材必须 floodfill，不能键控（会擦掉白围裙白袜）。

## 构建与验收

```powershell
python tools\web_build.py
$env:CGO_ENABLED="0"; go build -trimpath -ldflags "-s -w" -o EnvKit.exe .
node .gotmp\interact_live.js          # 八条判据，要 ALL PASS
go test -run 'TestPet|TestAI' .
```

动作专项（会等随机触发，或用 URL 参数强制）：

```powershell
node .gotmp\swing_shot.js             # 秋千三拍
node .gotmp\cooker_shot.js            # 电饭锅三拍
# 手动触发：/index.html?pet-idle=swing 或 ?pet-idle=rice
```

## 待办（没做，不是坏了）

- 两个待机动作各只有 3 拍；若要更细（5 拍）需要重画更紧凑的构图，否则 140px 容器里人会一次比一次小。
- 秋千三帧的木板横向位置差 ±15px（各帧构图生成时不同），静态截图能看出来，实际摆动时几乎不可见；要彻底齐就得重画。
- 醒来/吃饭的手感仍可再调，但当前没有已知缺陷。

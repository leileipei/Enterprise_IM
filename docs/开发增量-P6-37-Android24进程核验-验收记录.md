# P6-37 · Android API 24 进程核验

2026-12-29。基线 `31a9d478874e8f0ad3548d346b3e32c55ae06923`，模拟器受测提交 `a9752c00aef828ddd7e260b89873c2e1ba02843d`。后续仅添加本记录。代码只涉及原生运行器和测试。

## 复现与处理

在 API 24 模拟器上，主线两次运行分别在边界检查 pid-1、pid-5 中断。去掉边界专项独立运行恢复与后端验证，普通包启动时再现。三次均看到数字 PID，但 adb shell 返回 255，运行器均退出 1。保留三次失败，没有将有效输出视为命令成功。

仅 API 24 的在运行 PID 读取改用固定的 adb exec-out 脚本。每次请求使用独立随机标记，核对完整首尾、单一正整数、宿主和设备端退出码及空错误流。启动证据复核会重建命令并比对输出摘要。进程停止核对维持原逻辑。API 36 仍走 adb shell。

## 可复核命令

在对应提交根目录执行。下面用环境变量代替机器绝对路径，完整路径和每次参数见私有归档 commands37.txt。OUT 为本轮未占用的输出目录，SDK 和缓存均显式指定。

```sh
python3 -B -m unittest discover -s scripts/tests -p 'test_*py' -k test_android -k test_native -k test_mobile -k test_cross -v

# API 24 取 system-images;android-24;google_apis;arm64-v8a
# API 36 取 system-images;android-36;default;arm64-v8a
TMPDIR=/private/tmp PYTHONDONTWRITEBYTECODE=1 python3 -u scripts/build-client-mobile.py \
  --flutter-sdk "$FLUTTER_SDK" --pub-cache "$PUB_CACHE" --go /opt/homebrew/bin/go \
  --output "$OUT" --target android --android-sdk "$ANDROID_SDK" \
  --java-home "$JAVA_HOME" --gradle-cache "$GRADLE_CACHE" \
  --verify-simulator --simulator-runtime "$RUNTIME" --simulator-device-type pixel_7 \
  --verify-mobile-boundaries --verify-mobile-resume --verify-real-backend --export-acceptance

python3 -B scripts/test-native-clients.py --source a9752c00aef828ddd7e260b89873c2e1ba02843d \
  --runner-output "$OUT" --defer-physical --output "$ASSESSMENT"
```

首批 8 项测试先有 2 项报错，修复后全部成功。上列相关测试退出 0，共 160 项。两轮模拟器分别退出 0，各 18 条命令，已逐项复算标准输出和错误日志摘要。API 24 的 20 份进程日志均含完整标记及设备成功状态。两轮均验证启动、回调边界、恢复、隔离后端、临时签名包和清理。离线合同检查分开执行，两次各退出 2，状态 incomplete，各自仅导出 Android 构建和启动两项。

## 证据与限制

归档 `~/Documents/Codex/Enterprise_IM/P6-37-Android24-20261229/`，含失败记录，未归档构建样本。以下均为 SHA-256。

| 文件 | 摘要 |
| --- | --- |
| repo/android24/result.json | `b342f47ec0e00bb2ac65a0909329da287e63f469afedafb3c159f5d7c9752a01` |
| repo/android24b/result.json | `6cf573bc0fb08411ccc7783e9a63b9be6e3ed7a2c86fe1384d5bfce4dfea3915` |
| repo/android24resume/result.json | `dbb82f0c2eeca64b7c89a84664e61e8a98e1634e8c81af689421c093e382ab55` |
| pid-suite.txt | `049c76cf3377965e791b661054f15ef5d248a665f30587edd807ac916c7fb070` |
| pid/pid24/result.json | `ee18552052d0144a2cad3cb61b362cca9a18a47d4ef4a0f185bcb25be1d1cf4e` |
| pid/pid36/result.json | `393dc4c42b8b3a799b396cf7657395360a5126fb19ff1a7faec319cf2a50aff5` |
| SHA256SUMS | `40b4799fe8edf92cd9fb52af95beb650888fb7d11c4aa6b98a4e4110eb09fa6f` |

本次结果不证明主线 API 24 已修复、真机、正式签名、四平台整体验收或生产可用。前一轮完整集成与竞态回归仅对应主线的代码树。

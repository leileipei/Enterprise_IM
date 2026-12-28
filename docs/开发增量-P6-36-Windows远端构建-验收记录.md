# P6-36 · Windows 托管运行器专项

2026-12-28。基线 `d67da44d124ae4229d475499e0ac430b180b21f8`。远端 Windows 实测代码 `5ea595cc9458853bf79eb4d658cae1e032329b0a`。追加这份文档后未改动工作流、客户端或测试。

## 失败与修复

- [首轮主线](https://github.com/leileipei/Enterprise_IM/actions/runs/52188056501) 只抓取固定提交，Flutter 报 `0.0.0-unknown`，锁文件解析失败。改为抓取 3.47.3 标签，在执行任何 SDK 命令前强制验证提交 `e8113bf45620cbeb8aff64947ee4c93e16adb4cf`。仅在即将写入临时安全存储时登记清理需要的标识。
- [第二轮](https://github.com/leileipei/Enterprise_IM/actions/runs/52188458886) 在 `a619996` 记录 280 项成功、3 项失败。两项存储测试混用了目录分隔符，WSS 测试写死 Unix OpenSSL 路径。将临时目标目录改用原生路径，Windows 测试加载 openssl.exe，保留链接拒绝和 TLS 断言。未更改产品代码。
- [第三轮](https://github.com/leileipei/Enterprise_IM/actions/runs/52189028780) 的 Windows 作业 `161384093139` 全部步骤成功。共享测试 284 项，静态分析无问题，Release 构建、程序启动和参数拒绝共 9 个场景、原生回环 2 项、临时安全存储写入与重启后核对删除各 1 项。运行器为 windows-2025。

## 命令与证据

```sh
gh workflow run client-desktop.yml --ref main -f target=windows
gh workflow run client-desktop.yml --ref codex/p6-36-windows-ci -f target=windows
python3 "$HOME/Documents/Codex/Enterprise_IM/P6-36-Windows-20261228/verify.py"
```

三次触发命令均返回 0。远端任务前两轮失败退出 1，第三轮成功退出 0，具体步骤与参数见对应提交的 .github/workflows/client-desktop.yml。复核脚本在构建归档有效期内可重复核对内容和摘要。

从 GitHub 拉取产物 18007183561，仅在内存中核对，未执行下载的程序。外层 SHA-256 与 GitHub 上报值一致，运行包内 21 个文件通过 CRC，运行包与清单哈希一致，EXE 和启动报告哈希一致。启动脚本记录 9 项成功，清理无失败。

| 内容 | SHA-256 |
| --- | --- |
| GitHub 产物 | `d19e189461e485cb9e048d1bcaf82701dd610e70d630de8660d1c1b07cedf4a3` |
| windows-runtime.zip | `d0e454e6c2691041286471953b3440224b86360d6a57e16c166ac3f6f8a2de9d` |
| enterprise_im.exe | `bd22773f653f50b27f4c04d933ef135759fe8bd9c04057efad90a4c295939910` |
| 本地 SHA256SUMS | `7404d14379ca7c0b1274936181f4afba09d45755dacea1d3a3ec247a438a81d7` |
| startup-summary.json | `55c94dea70cb3a7bb9d3c03a05fffdbea8988dfda2c7a008a0ba8bea637c3d01` |

本机摘要归档 `~/Documents/Codex/Enterprise_IM/P6-36-Windows-20261228/`。未归档构建样本。手动运行只选择 Windows，macOS 作业按条件跳过。以上不证明 Windows 10 基线、安装、签名、完整业务联调、其他平台或生产环境放行。

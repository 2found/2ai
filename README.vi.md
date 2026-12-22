# 2ai

**Nền tảng AI cho hệ thống cần model, công cụ và agent.**

> **Repo này đã đóng băng.** Việc phát triển ở đây đã dừng, v0.5.7 là bản phát
> hành cuối. Các tag đã phát hành vẫn tải được bằng `go get`; không nhận issue
> hay pull request mới.

[English](README.md) · [Tiếng Việt](README.vi.md) · [2found](https://2found.dev)

2ai là thư viện Go để xây ứng dụng AI trên cùng hợp đồng provider, vòng lặp
agent native và telemetry. Đây là nền tảng của
[2agent / Soot](https://github.com/2found/2agent) và AgentRay. Ứng dụng dùng
thư viện tự giữ cấu hình, credential, quyền truy cập và dữ liệu lâu dài.

## Bắt đầu trong một phút

Cần **Go 1.25 trở lên**. Để truy cập repo private, xác thực GitHub và đặt
`GOPRIVATE=github.com/2found/*` trước khi tải module.

```sh
git clone https://github.com/2found/2ai.git
cd 2ai
go mod download
go run ./examples/scripted
```

Kết quả: `Hello from 2ai.` Ví dụ dùng agent native với provider giả lập;
không cần API key, dịch vụ bên ngoài hay JavaScript runtime.
Đọc [ví dụ đầy đủ](examples/scripted/main.go), rồi xem API công khai:

```sh
go doc ./core/agentcore.Config
go doc ./core/ai.FallbackProvider
go doc ./core/telemetry.NewInMemory
```

Thêm 2ai vào Go module của bạn:

```sh
go get github.com/2found/2ai@main
```

Go ghi phiên bản theo commit vào `go.mod`. Commit cả `go.mod` và `go.sum`;
pin phiên bản đó khi triển khai. Import các package như
`github.com/2found/2ai/core/ai` và `github.com/2found/2ai/core/agentcore`.

## Chọn đúng lớp cần dùng

| Package | Dùng cho | Tài liệu |
| --- | --- | --- |
| `core/ai`, `core/ai/protocol`, `core/ai/jscompat` | Transcript, stream provider, OAuth, retry/fallback và lớp JS-semantics ở lá | [AI](core/ai/README.md) |
| `core/agentcore` | Ghép agent, giới hạn, policy và quyền gọi tool | [AgentCore](core/agentcore/README.md) |
| `core/agentcore/engine` | Vòng lặp native và event stream cấp thấp | [Engine](core/agentcore/engine/README.md) |
| `core/agentcore/host` | Checkpoint và tiện ích chung cho host | `go doc ./core/agentcore/host` |
| `feature/plugins` | Goal, memory, todo, job, subagent, tìm tool và guard | [Plugins](feature/plugins/README.md) |
| `core/telemetry`, `core/telemetry/export` | Ghi span và xuất span đã kết thúc | [Telemetry](core/telemetry/README.md) |
| `feature/mcp`, `feature/mcp/oauth` | Client MCP qua streamable HTTP (JSON/SSE, phiên, giới hạn kích thước, lỗi 401 có kiểu) và hàm OAuth 2.1 thuần (khám phá, PKCE, đăng ký động, đổi token) | [MCP](feature/mcp/README.md) |
| `compose/mcptools` | Server MCP thành nhóm tool hoãn nạp sau `tool_search` | [MCP tools](compose/mcptools/README.md) |
| `feature/credential` | Vault trong bộ nhớ và tham chiếu secret | `go doc ./feature/credential` |
| `feature/sandbox` | File, shell, HTTP và công cụ thực thi do host cấp | `go doc ./feature/sandbox` |
| `feature/sandbox/osbox` | Backend sandbox của hệ điều hành: Seatbelt trên macOS, bubblewrap trên Linux, danh sách host được ra mạng | `go doc ./feature/sandbox/osbox` |
| `core/jsonjs` | JSON không mất dữ liệu và identity của value | `go doc ./core/jsonjs` |
| `compose/preset` | Bộ plugin mặc định trong một lời gọi | [Preset](compose/preset/README.md) |

Thành phần đầu của đường dẫn là lớp: `core` chỉ import `core`, mỗi `feature`
import `core` và không import feature khác, `compose` ghép các feature, còn
`test` không bao giờ được code production import. `test/layering` giữ luật này.

Nền tảng này không chứa application server, database sản phẩm hay CLI.
Dùng [2agent](https://github.com/2found/2agent) để có workspace, hội thoại,
lịch chạy, pack và app của Soot.

## Những hợp đồng cần giữ

- Provider giữ thứ tự nội dung, thinking signature, tool ID và usage.
- AI sở hữu retry/fallback có giới hạn. Khi đã có output hiển thị, cancellation
  hoặc lỗi host, fallback dừng; host gắn callback lưu lựa chọn và usage.
- AgentCore sở hữu một vòng lặp model. Engine nằm dưới policy ứng dụng;
  plugin mở rộng composition, không tạo runtime thứ hai.
- Plugin subagent native sở hữu hướng dẫn giao việc ngay trong schema tool;
  host cung cấp đích được phép và callback thực thi, skill cung cấp kiến thức
  chuyên môn. Không cần agent điều phối riêng hay vòng lặp model thứ hai.
- Host giải credential và cấp quyền tool. Cài capability không tự cấp quyền.
  Thư mục workspace không tạo môi trường cách ly hệ điều hành;
  `feature/sandbox/osbox` thì có, và binary của host phải gọi
  `osbox.MaybeRunHelper()` ngay đầu `main`.
- Checkpoint native và identity của value có quy tắc sở hữu. Đọc tài liệu
  package trước khi sao chép state hoặc xử lý event đồng thời.

Các transport native đã cấu hình sẵn gồm Codex, Claude Code, Antigravity, Devin
và endpoint tương thích OpenAI, bao gồm Gemini. Mức hỗ trợ tùy provider;
[tài liệu AI](core/ai/README.md) là hợp đồng, không phải cam kết hỗ trợ mọi model
trong catalog.

## Phát triển và kiểm chứng

```sh
go test -race ./...
go vet ./...
go run ./examples/scripted
```

Kiểm tra thông thường dùng fixture ghi sẵn, provider giả lập và HTTP server local.
Cài Node.js 22.15+ và Python 3 để chạy test eval tùy chọn của sandbox;
bản thân thư viện Go không phụ thuộc JavaScript runtime.
Test gọi provider thật hoặc Docker bị bỏ qua khi chưa cung cấp điều kiện chạy
rõ ràng. Bộ test sandbox hệ điều hành chạy thẳng trên macOS; trên Linux nó cần
bubblewrap, và `scripts/sandboxtest/run.sh` chạy nó trong container. Suite kiểm tra lỗi, cancellation, quyền, usage khi retry và concurrency.
Không cần checkout repo bên cạnh hay `replace` local. Khi sửa nhiều repo cùng
lúc, dùng Go workspace không commit.

## Phát hành theo phiên bản

Push `VERSION` mới lên `main` chỉ phát hành sau khi CI đạt. Mỗi tag cung cấp
source Go module, tài liệu cùng phiên bản và danh sách tải có checksum.
[Quy tắc release](docs/release.md) · [Release và tải về](https://github.com/2found/2ai/releases).
Pin tag `v<version>` đã phát hành khi dùng; `@main` ở trên dành cho phát triển.

## Dành cho coding agent

Đọc [AGENTS.md](AGENTS.md) trước để biết ranh giới sở hữu, lệnh kiểm tra và
quy tắc credential. Tiếp theo đọc README gần package và boundary test; dùng
`go doc` để xem type công khai. Giữ runtime behavior ở đúng lớp sở hữu;
kiến thức workload thuộc config, skill hoặc tool của ứng dụng sử dụng thư viện.
Cập nhật đồng thời README này và [bản tiếng Anh](README.md) khi đổi cách cài
đặt hoặc hành vi hỗ trợ.

## Nguồn gốc và giấy phép

Tách từ các package AI dùng chung của AgentRay. [SOURCE.json](SOURCE.json) ghi
commit nguồn, hash file gốc và ánh xạ đường dẫn. `credential`, `sandbox`,
JSON primitive và test helper đi cùng ba package chính để ứng dụng build độc lập.
Application và analytics của AgentRay ở lại repo riêng.

[MIT](LICENSE), giữ nguyên các notice gốc. Thành phần kế thừa Pi, TypeBox,
partial-json và Unicode giữ notice riêng cạnh source
(`LICENSE.pi` trong `core/ai`, `core/agentcore/engine` và `core/telemetry`).
Bản port Pi kế thừa
[earendil-works/pi](https://github.com/earendil-works/pi/tree/eeac84ca92498ac18b6832754d01aef1d3c5f654)
ở commit `eeac84ca`.

Một project của [2found](https://2found.dev). **From idea to company.**

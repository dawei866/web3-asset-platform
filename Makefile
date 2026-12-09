# Web3资产业务中台 构建脚本（GNU Make / Windows Git Bash 均可使用）
BINARY   := asset-platform
BUILD    := build
GO       := go

.PHONY: build run vet tidy test test-unit test-int clean

# 编译服务端二进制
build:
	$(GO) build -o $(BUILD)/$(BINARY)$(shell go env GOEXE) ./cmd/server

# 本地运行（默认 mock 链，config.yaml 可切换 eth/Sepolia）
run:
	$(GO) run ./cmd/server

tidy:
	$(GO) mod tidy

vet:
	$(GO) vet ./...

# 全量测试 = 静态检查 + 纯逻辑单测 + 集成测试
test: vet test-unit test-int

# 纯逻辑单测（无需数据库）
test-unit:
	$(GO) test ./internal/chain/ ./internal/model/ ./internal/pkg/u/ ./internal/service/ -count=1

# 集成测试（自动启动嵌入式 PostgreSQL，覆盖文档六大测试要点；无需本机安装PG）
test-int:
	$(GO) test ./internal/inttest/ -v -count=1 -timeout 9m

clean:
	-@rm -rf $(BUILD)

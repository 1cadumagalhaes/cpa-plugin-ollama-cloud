PLUGIN_ID := ollama-cloud-quota
VERSION := 0.1.0
OUT := dist

.PHONY: all clean linux linux-amd64 linux-arm64
all: linux
linux: linux-amd64 linux-arm64
linux-amd64:
	mkdir -p $(OUT)
	CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build -buildmode=c-shared -o $(OUT)/$(PLUGIN_ID).so .
	rm -f $(OUT)/$(PLUGIN_ID).h
linux-arm64:
	mkdir -p $(OUT)
	docker build -f Dockerfile.arm64 -t cpa-ollama-cloud-arm64 .
	docker run --rm -v "$(CURDIR):/src" -w /src cpa-ollama-cloud-arm64 sh -c 'CGO_ENABLED=1 GOOS=linux GOARCH=arm64 CC=aarch64-linux-gnu-gcc go build -buildmode=c-shared -o $(OUT)/$(PLUGIN_ID)-arm64.so .'
	rm -f $(OUT)/$(PLUGIN_ID)-arm64.h
clean:
	rm -rf $(OUT)

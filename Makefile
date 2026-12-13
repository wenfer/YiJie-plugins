.PHONY: all build cross-build test vet package-openlist package-pan115 package-quark package-qbittorrent package-transmission package-aria2 package-all clean

VERSION ?= $(shell TZ=Asia/Shanghai date +%g.%V).1
LDFLAGS := -s -w -X main.pluginVersion=$(VERSION)

all: package-all

build:
	@mkdir -p bin
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin ./plugins/datasource/openlist
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin ./plugins/datasource/pan115
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/quark-plugin ./plugins/datasource/quark
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/qbittorrent-plugin ./plugins/downloader/qbittorrent
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/transmission-plugin ./plugins/downloader/transmission
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/aria2-plugin ./plugins/downloader/aria2

cross-build:
	@mkdir -p bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin-linux-amd64 ./plugins/datasource/openlist
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin-linux-arm64 ./plugins/datasource/openlist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin-linux-amd64 ./plugins/datasource/pan115
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin-linux-arm64 ./plugins/datasource/pan115
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/quark-plugin-linux-amd64 ./plugins/datasource/quark
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/quark-plugin-linux-arm64 ./plugins/datasource/quark
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/qbittorrent-plugin-linux-amd64 ./plugins/downloader/qbittorrent
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/qbittorrent-plugin-linux-arm64 ./plugins/downloader/qbittorrent
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/transmission-plugin-linux-amd64 ./plugins/downloader/transmission
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/transmission-plugin-linux-arm64 ./plugins/downloader/transmission
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/aria2-plugin-linux-amd64 ./plugins/downloader/aria2
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/aria2-plugin-linux-arm64 ./plugins/downloader/aria2

test:
	go test -race -count=1 ./...

vet:
	go vet ./...

package-openlist:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin ./plugins/datasource/openlist
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin-arm64 ./plugins/datasource/openlist
	go run -ldflags "$(LDFLAGS)" ./plugins/datasource/openlist --print-manifest > dist/manifest.json
	tar -czf dist/yijie-openlist-bridge-$(VERSION)-linux-amd64.tar.gz -C dist manifest.json -C ../bin openlist-plugin
	cp bin/openlist-plugin-arm64 dist/openlist-plugin
	tar -czf dist/yijie-openlist-bridge-$(VERSION)-linux-arm64.tar.gz -C dist manifest.json openlist-plugin
	rm -f dist/manifest.json dist/openlist-plugin

package-pan115:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin ./plugins/datasource/pan115
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin-arm64 ./plugins/datasource/pan115
	go run -ldflags "$(LDFLAGS)" ./plugins/datasource/pan115 --print-manifest > dist/manifest.json
	tar -czf dist/yijie-pan115-storage-$(VERSION)-linux-amd64.tar.gz -C dist manifest.json -C ../bin pan115-plugin
	cp bin/pan115-plugin-arm64 dist/pan115-plugin
	tar -czf dist/yijie-pan115-storage-$(VERSION)-linux-arm64.tar.gz -C dist manifest.json pan115-plugin
	rm -f dist/manifest.json dist/pan115-plugin

package-quark:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/quark-plugin ./plugins/datasource/quark
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/quark-plugin-arm64 ./plugins/datasource/quark
	go run -ldflags "$(LDFLAGS)" ./plugins/datasource/quark --print-manifest > dist/manifest.json
	tar -czf dist/yijie-quark-storage-$(VERSION)-linux-amd64.tar.gz -C dist manifest.json -C ../bin quark-plugin
	cp bin/quark-plugin-arm64 dist/quark-plugin
	tar -czf dist/yijie-quark-storage-$(VERSION)-linux-arm64.tar.gz -C dist manifest.json quark-plugin
	rm -f dist/manifest.json dist/quark-plugin

package-qbittorrent:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/qbittorrent-plugin ./plugins/downloader/qbittorrent
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/qbittorrent-plugin-arm64 ./plugins/downloader/qbittorrent
	go run -ldflags "$(LDFLAGS)" ./plugins/downloader/qbittorrent --print-manifest > dist/manifest.json
	tar -czf dist/yijie-qbittorrent-transfer-$(VERSION)-linux-amd64.tar.gz -C dist manifest.json -C ../bin qbittorrent-plugin
	cp bin/qbittorrent-plugin-arm64 dist/qbittorrent-plugin
	tar -czf dist/yijie-qbittorrent-transfer-$(VERSION)-linux-arm64.tar.gz -C dist manifest.json qbittorrent-plugin
	rm -f dist/manifest.json dist/qbittorrent-plugin

package-transmission:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/transmission-plugin ./plugins/downloader/transmission
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/transmission-plugin-arm64 ./plugins/downloader/transmission
	go run -ldflags "$(LDFLAGS)" ./plugins/downloader/transmission --print-manifest > dist/manifest.json
	tar -czf dist/yijie-transmission-transfer-$(VERSION)-linux-amd64.tar.gz -C dist manifest.json -C ../bin transmission-plugin
	cp bin/transmission-plugin-arm64 dist/transmission-plugin
	tar -czf dist/yijie-transmission-transfer-$(VERSION)-linux-arm64.tar.gz -C dist manifest.json transmission-plugin
	rm -f dist/manifest.json dist/transmission-plugin

package-aria2:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/aria2-plugin ./plugins/downloader/aria2
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/aria2-plugin-arm64 ./plugins/downloader/aria2
	go run -ldflags "$(LDFLAGS)" ./plugins/downloader/aria2 --print-manifest > dist/manifest.json
	tar -czf dist/yijie-aria2-transfer-$(VERSION)-linux-amd64.tar.gz -C dist manifest.json -C ../bin aria2-plugin
	cp bin/aria2-plugin-arm64 dist/aria2-plugin
	tar -czf dist/yijie-aria2-transfer-$(VERSION)-linux-arm64.tar.gz -C dist manifest.json aria2-plugin
	rm -f dist/manifest.json dist/aria2-plugin

package-all: package-openlist package-pan115 package-quark package-qbittorrent package-transmission package-aria2
	go run ./cmd/gen-registry -dir dist -release "$(VERSION)" -out dist/registry.json -sums dist/SHA256SUMS.txt

clean:
	rm -rf bin dist

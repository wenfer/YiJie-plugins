.PHONY: all build cross-build test vet package-openlist package-pan115 package-pan123 package-alipan package-pikpak package-guangya package-halalcloud package-quark package-qbittorrent package-transmission package-aria2 package-cd2 package-covergen package-all clean

VERSION ?= $(shell TZ=Asia/Shanghai date +%g.%V).1
LDFLAGS := -s -w -X main.pluginVersion=$(VERSION)

all: package-all

build:
	@mkdir -p bin
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin ./plugins/datasource/openlist
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin ./plugins/datasource/pan115
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan123-plugin ./plugins/datasource/pan123
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/alipan-plugin ./plugins/datasource/alipan
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pikpak-plugin ./plugins/datasource/pikpak
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/guangya-plugin ./plugins/datasource/guangya
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/halalcloud-plugin ./plugins/datasource/halalcloud
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/quark-plugin ./plugins/datasource/quark
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/qbittorrent-plugin ./plugins/downloader/qbittorrent
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/transmission-plugin ./plugins/downloader/transmission
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/aria2-plugin ./plugins/downloader/aria2
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/cd2-plugin ./plugins/downloader/cd2
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/covergen-plugin ./plugins/artwork/covergen

cross-build:
	@mkdir -p bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin-linux-amd64 ./plugins/datasource/openlist
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin-linux-arm64 ./plugins/datasource/openlist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin-linux-amd64 ./plugins/datasource/pan115
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin-linux-arm64 ./plugins/datasource/pan115
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan123-plugin-linux-amd64 ./plugins/datasource/pan123
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan123-plugin-linux-arm64 ./plugins/datasource/pan123
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/alipan-plugin-linux-amd64 ./plugins/datasource/alipan
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/alipan-plugin-linux-arm64 ./plugins/datasource/alipan
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pikpak-plugin-linux-amd64 ./plugins/datasource/pikpak
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pikpak-plugin-linux-arm64 ./plugins/datasource/pikpak
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/guangya-plugin-linux-amd64 ./plugins/datasource/guangya
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/guangya-plugin-linux-arm64 ./plugins/datasource/guangya
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/halalcloud-plugin-linux-amd64 ./plugins/datasource/halalcloud
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/halalcloud-plugin-linux-arm64 ./plugins/datasource/halalcloud
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/quark-plugin-linux-amd64 ./plugins/datasource/quark
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/quark-plugin-linux-arm64 ./plugins/datasource/quark
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/qbittorrent-plugin-linux-amd64 ./plugins/downloader/qbittorrent
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/qbittorrent-plugin-linux-arm64 ./plugins/downloader/qbittorrent
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/transmission-plugin-linux-amd64 ./plugins/downloader/transmission
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/transmission-plugin-linux-arm64 ./plugins/downloader/transmission
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/aria2-plugin-linux-amd64 ./plugins/downloader/aria2
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/aria2-plugin-linux-arm64 ./plugins/downloader/aria2
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/cd2-plugin-linux-amd64 ./plugins/downloader/cd2
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/cd2-plugin-linux-arm64 ./plugins/downloader/cd2
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/covergen-plugin-linux-amd64 ./plugins/artwork/covergen
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/covergen-plugin-linux-arm64 ./plugins/artwork/covergen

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

package-pan123:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan123-plugin ./plugins/datasource/pan123
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan123-plugin-arm64 ./plugins/datasource/pan123
	go run -ldflags "$(LDFLAGS)" ./plugins/datasource/pan123 --print-manifest > dist/manifest.json
	tar -czf dist/yijie-pan123-storage-$(VERSION)-linux-amd64.tar.gz -C dist manifest.json -C ../bin pan123-plugin
	cp bin/pan123-plugin-arm64 dist/pan123-plugin
	tar -czf dist/yijie-pan123-storage-$(VERSION)-linux-arm64.tar.gz -C dist manifest.json pan123-plugin
	rm -f dist/manifest.json dist/pan123-plugin

package-alipan:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/alipan-plugin ./plugins/datasource/alipan
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/alipan-plugin-arm64 ./plugins/datasource/alipan
	go run -ldflags "$(LDFLAGS)" ./plugins/datasource/alipan --print-manifest > dist/manifest.json
	tar -czf dist/yijie-alipan-storage-$(VERSION)-linux-amd64.tar.gz -C dist manifest.json -C ../bin alipan-plugin
	cp bin/alipan-plugin-arm64 dist/alipan-plugin
	tar -czf dist/yijie-alipan-storage-$(VERSION)-linux-arm64.tar.gz -C dist manifest.json alipan-plugin
	rm -f dist/manifest.json dist/alipan-plugin

package-pikpak:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pikpak-plugin ./plugins/datasource/pikpak
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pikpak-plugin-arm64 ./plugins/datasource/pikpak
	go run -ldflags "$(LDFLAGS)" ./plugins/datasource/pikpak --print-manifest > dist/manifest.json
	tar -czf dist/yijie-pikpak-storage-$(VERSION)-linux-amd64.tar.gz -C dist manifest.json -C ../bin pikpak-plugin
	cp bin/pikpak-plugin-arm64 dist/pikpak-plugin
	tar -czf dist/yijie-pikpak-storage-$(VERSION)-linux-arm64.tar.gz -C dist manifest.json pikpak-plugin
	rm -f dist/manifest.json dist/pikpak-plugin

package-guangya:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/guangya-plugin ./plugins/datasource/guangya
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/guangya-plugin-arm64 ./plugins/datasource/guangya
	go run -ldflags "$(LDFLAGS)" ./plugins/datasource/guangya --print-manifest > dist/manifest.json
	tar -czf dist/yijie-guangya-storage-$(VERSION)-linux-amd64.tar.gz -C dist manifest.json -C ../bin guangya-plugin
	cp bin/guangya-plugin-arm64 dist/guangya-plugin
	tar -czf dist/yijie-guangya-storage-$(VERSION)-linux-arm64.tar.gz -C dist manifest.json guangya-plugin
	rm -f dist/manifest.json dist/guangya-plugin

package-halalcloud:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/halalcloud-plugin ./plugins/datasource/halalcloud
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/halalcloud-plugin-arm64 ./plugins/datasource/halalcloud
	go run -ldflags "$(LDFLAGS)" ./plugins/datasource/halalcloud --print-manifest > dist/manifest.json
	tar -czf dist/yijie-halalcloud-storage-$(VERSION)-linux-amd64.tar.gz -C dist manifest.json -C ../bin halalcloud-plugin
	cp bin/halalcloud-plugin-arm64 dist/halalcloud-plugin
	tar -czf dist/yijie-halalcloud-storage-$(VERSION)-linux-arm64.tar.gz -C dist manifest.json halalcloud-plugin
	rm -f dist/manifest.json dist/halalcloud-plugin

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

package-cd2:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/cd2-plugin ./plugins/downloader/cd2
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/cd2-plugin-arm64 ./plugins/downloader/cd2
	go run -ldflags "$(LDFLAGS)" ./plugins/downloader/cd2 --print-manifest > dist/manifest.json
	tar -czf dist/yijie-cd2-transfer-$(VERSION)-linux-amd64.tar.gz -C dist manifest.json -C ../bin cd2-plugin
	cp bin/cd2-plugin-arm64 dist/cd2-plugin
	tar -czf dist/yijie-cd2-transfer-$(VERSION)-linux-arm64.tar.gz -C dist manifest.json cd2-plugin
	rm -f dist/manifest.json dist/cd2-plugin

package-covergen:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/covergen-plugin ./plugins/artwork/covergen
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/covergen-plugin-arm64 ./plugins/artwork/covergen
	go run -ldflags "$(LDFLAGS)" ./plugins/artwork/covergen --print-manifest > dist/manifest.json
	tar -czf dist/yijie-covergen-artwork-$(VERSION)-linux-amd64.tar.gz -C dist manifest.json -C ../bin covergen-plugin
	cp bin/covergen-plugin-arm64 dist/covergen-plugin
	tar -czf dist/yijie-covergen-artwork-$(VERSION)-linux-arm64.tar.gz -C dist manifest.json covergen-plugin
	rm -f dist/manifest.json dist/covergen-plugin

package-all: package-openlist package-pan115 package-pan123 package-alipan package-pikpak package-guangya package-halalcloud package-quark package-qbittorrent package-transmission package-aria2 package-cd2 package-covergen
	go run ./cmd/gen-registry -dir dist -release "$(VERSION)" -out dist/registry.json -sums dist/SHA256SUMS.txt

clean:
	rm -rf bin dist

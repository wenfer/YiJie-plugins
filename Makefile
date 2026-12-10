.PHONY: all build cross-build test package-openlist package-pan115 package-qbittorrent package-transmission package-aria2 package-all clean

LDFLAGS := -s -w

all: package-all

build:
	@mkdir -p bin
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin ./plugins/openlist
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin ./plugins/pan115
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/qbittorrent-plugin ./plugins/qbittorrent
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/transmission-plugin ./plugins/transmission
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/aria2-plugin ./plugins/aria2

cross-build:
	@mkdir -p bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin-linux-amd64 ./plugins/openlist
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin-linux-arm64 ./plugins/openlist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin-linux-amd64 ./plugins/pan115
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin-linux-arm64 ./plugins/pan115
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/qbittorrent-plugin-linux-amd64 ./plugins/qbittorrent
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/qbittorrent-plugin-linux-arm64 ./plugins/qbittorrent
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/transmission-plugin-linux-amd64 ./plugins/transmission
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/transmission-plugin-linux-arm64 ./plugins/transmission
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/aria2-plugin-linux-amd64 ./plugins/aria2
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/aria2-plugin-linux-arm64 ./plugins/aria2

test:
	go test -count=1 ./...

package-openlist:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin ./plugins/openlist
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin-arm64 ./plugins/openlist
	go run ./plugins/openlist --print-manifest > dist/manifest.json
	tar -czf dist/yijie-openlist-bridge-2.0.0-linux-amd64.tar.gz -C dist manifest.json -C ../bin openlist-plugin
	cp bin/openlist-plugin-arm64 dist/openlist-plugin
	tar -czf dist/yijie-openlist-bridge-2.0.0-linux-arm64.tar.gz -C dist manifest.json openlist-plugin
	rm -f dist/manifest.json dist/openlist-plugin

package-pan115:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin ./plugins/pan115
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin-arm64 ./plugins/pan115
	go run ./plugins/pan115 --print-manifest > dist/manifest.json
	tar -czf dist/yijie-pan115-storage-2.0.0-linux-amd64.tar.gz -C dist manifest.json -C ../bin pan115-plugin
	cp bin/pan115-plugin-arm64 dist/pan115-plugin
	tar -czf dist/yijie-pan115-storage-2.0.0-linux-arm64.tar.gz -C dist manifest.json pan115-plugin
	rm -f dist/manifest.json dist/pan115-plugin

package-qbittorrent:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/qbittorrent-plugin ./plugins/qbittorrent
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/qbittorrent-plugin-arm64 ./plugins/qbittorrent
	go run ./plugins/qbittorrent --print-manifest > dist/manifest.json
	tar -czf dist/yijie-qbittorrent-transfer-2.0.0-linux-amd64.tar.gz -C dist manifest.json -C ../bin qbittorrent-plugin
	cp bin/qbittorrent-plugin-arm64 dist/qbittorrent-plugin
	tar -czf dist/yijie-qbittorrent-transfer-2.0.0-linux-arm64.tar.gz -C dist manifest.json qbittorrent-plugin
	rm -f dist/manifest.json dist/qbittorrent-plugin

package-transmission:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/transmission-plugin ./plugins/transmission
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/transmission-plugin-arm64 ./plugins/transmission
	go run ./plugins/transmission --print-manifest > dist/manifest.json
	tar -czf dist/yijie-transmission-transfer-2.0.0-linux-amd64.tar.gz -C dist manifest.json -C ../bin transmission-plugin
	cp bin/transmission-plugin-arm64 dist/transmission-plugin
	tar -czf dist/yijie-transmission-transfer-2.0.0-linux-arm64.tar.gz -C dist manifest.json transmission-plugin
	rm -f dist/manifest.json dist/transmission-plugin

package-aria2:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/aria2-plugin ./plugins/aria2
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/aria2-plugin-arm64 ./plugins/aria2
	go run ./plugins/aria2 --print-manifest > dist/manifest.json
	tar -czf dist/yijie-aria2-transfer-2.0.0-linux-amd64.tar.gz -C dist manifest.json -C ../bin aria2-plugin
	cp bin/aria2-plugin-arm64 dist/aria2-plugin
	tar -czf dist/yijie-aria2-transfer-2.0.0-linux-arm64.tar.gz -C dist manifest.json aria2-plugin
	rm -f dist/manifest.json dist/aria2-plugin

package-all: package-openlist package-pan115 package-qbittorrent package-transmission package-aria2

clean:
	rm -rf bin dist

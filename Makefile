.PHONY: all build cross-build test package-openlist package-pan115 package-all clean

LDFLAGS := -s -w

all: package-all

build:
	@mkdir -p bin
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin ./plugins/openlist
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin ./plugins/pan115

cross-build:
	@mkdir -p bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin-linux-amd64 ./plugins/openlist
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin-linux-arm64 ./plugins/openlist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin-linux-amd64 ./plugins/pan115
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin-linux-arm64 ./plugins/pan115

test:
	go test -count=1 ./...

package-openlist:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin ./plugins/openlist
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/openlist-plugin-arm64 ./plugins/openlist
	./bin/openlist-plugin --print-manifest > dist/manifest.json
	tar -czf dist/yijie-openlist-bridge-0.4.0-linux-amd64.tar.gz -C dist manifest.json -C ../bin openlist-plugin
	cp bin/openlist-plugin-arm64 dist/openlist-plugin
	tar -czf dist/yijie-openlist-bridge-0.4.0-linux-arm64.tar.gz -C dist manifest.json openlist-plugin
	rm -f dist/manifest.json dist/openlist-plugin

package-pan115:
	@mkdir -p dist bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin ./plugins/pan115
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/pan115-plugin-arm64 ./plugins/pan115
	./bin/pan115-plugin --print-manifest > dist/manifest.json
	tar -czf dist/yijie-pan115-storage-0.2.0-linux-amd64.tar.gz -C dist manifest.json -C ../bin pan115-plugin
	cp bin/pan115-plugin-arm64 dist/pan115-plugin
	tar -czf dist/yijie-pan115-storage-0.2.0-linux-arm64.tar.gz -C dist manifest.json pan115-plugin
	rm -f dist/manifest.json dist/pan115-plugin

package-all: package-openlist package-pan115

clean:
	rm -rf bin dist

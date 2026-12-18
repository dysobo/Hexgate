module github.com/Qoo-330ml/Hexgate/drivers/123pan

go 1.26.0

require (
	github.com/Qoo-330ml/Hexgate/pkg/vfsplugin v0.0.0
	github.com/okatu-loli/go-123pan v1.2.0
)

require golang.org/x/time v0.12.0 // indirect

replace github.com/Qoo-330ml/Hexgate/pkg/vfsplugin => ../../pkg/vfsplugin

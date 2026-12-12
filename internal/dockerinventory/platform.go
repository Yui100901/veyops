package dockerinventory

// SupportsVariant checks Engine compatibility with the image variant.
// Empty denotes the native default architecture for a Docker image.
func SupportsVariant(arch, wanted, host string) bool {
	if wanted == "" || wanted == host {
		return true
	}
	if arch == "arm64" && (wanted == "v8" || wanted == "v8.0") {
		return host == "" || host == "v8" || host == "v8.0"
	}
	return arch == "amd64" && wanted == "v1" && host == ""
}

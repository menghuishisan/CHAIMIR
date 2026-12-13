package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
)

func main() {
	arch := flag.String("arch", "", "target architecture")
	version := flag.String("version", "", "Kubernetes release")
	binaries := flag.String("binaries", "", "rebuilt Kubernetes programs")
	components := flag.String("components", "", "rebuilt native node services")
	proxyRoot := flag.String("proxy-root", "", "native proxy userspace tar")
	lock := flag.String("lock", "", "pinned upstream image references")
	output := flag.String("output", "", "Kind preload directory")
	flag.Parse()
	if (*arch != "amd64" && *arch != "arm64") || *version == "" || *binaries == "" || *components == "" || *proxyRoot == "" || *lock == "" || *output == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "all node OCI build inputs are required")
		os.Exit(2)
	}
	if err := build(*arch, *version, *binaries, *components, *proxyRoot, *lock, *output); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func build(arch, version, binaries, components, proxyRoot, lock, output string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	file, err := os.Open(lock)
	if err != nil {
		return err
	}
	defer file.Close()
	images := map[string]v1.Image{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) != 2 {
			return fmt.Errorf("invalid preload lock: %s", line)
		}
		if _, duplicate := images[parts[0]]; duplicate {
			return fmt.Errorf("duplicate preload: %s", parts[0])
		}
		ref, err := name.NewDigest(parts[0]+"@"+parts[1], name.StrictValidation)
		if err != nil {
			return err
		}
		image, err := remote.Image(ref, remote.WithContext(ctx), remote.WithPlatform(v1.Platform{OS: "linux", Architecture: arch}))
		if err != nil {
			return fmt.Errorf("pull %s: %w", ref, err)
		}
		images[parts[0]] = image
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	required := []string{"registry.k8s.io/build-image/go-runner:v2.4.0-go1.26.11-bookworm.0", "registry.k8s.io/pause:3.10.2"}
	if len(images) != len(required) {
		return fmt.Errorf("unexpected native preload closure")
	}
	for _, reference := range required {
		if _, ok := images[reference]; !ok {
			return fmt.Errorf("missing native preload: %s", reference)
		}
	}
	if err := os.MkdirAll(output, 0755); err != nil {
		return err
	}
	static, ok := images["registry.k8s.io/build-image/go-runner:v2.4.0-go1.26.11-bookworm.0"]
	if !ok {
		return fmt.Errorf("missing native static base")
	}
	delete(images, "registry.k8s.io/build-image/go-runner:v2.4.0-go1.26.11-bookworm.0")
	for _, component := range []string{"kube-apiserver", "kube-controller-manager", "kube-scheduler", "kube-proxy"} {
		base := static
		if component == "kube-proxy" {
			layer, err := tarball.LayerFromFile(proxyRoot)
			if err != nil {
				return err
			}
			base, err = mutate.AppendLayers(empty.Image, layer)
			if err != nil {
				return err
			}
		}
		layer, err := programLayer(binaries, [][2]string{{component, "usr/local/bin/" + component}, {"kube-log-runner", "go-runner"}, {"LICENSE", "LICENSES/kubernetes/LICENSE"}})
		if err != nil {
			return err
		}
		image, err := mutate.AppendLayers(base, layer)
		if err != nil {
			return err
		}
		config, err := image.ConfigFile()
		if err != nil {
			return err
		}
		config = config.DeepCopy()
		config.OS, config.Architecture = "linux", arch
		config.Config.Entrypoint = []string{"/go-runner"}
		config.Config.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt"}
		image, err = mutate.ConfigFile(image, config)
		if err != nil {
			return err
		}
		images["registry.k8s.io/"+component+":"+version] = image
	}
	for _, component := range []struct {
		name, reference, target string
	}{
		{"etcd", "registry.k8s.io/etcd:3.6.17-0", "usr/local/bin/etcd"},
		{"coredns", "registry.k8s.io/coredns/coredns:v1.15.0", "coredns"},
		{"local-path-provisioner", storageProvisionerImage, "usr/local/bin/local-path-provisioner"},
	} {
		entries := [][2]string{{component.name, component.target}, {component.name + ".LICENSE", "LICENSES/" + component.name + "/LICENSE"}}
		if component.name == "etcd" {
			entries = append(entries, [2]string{"etcdctl", "usr/local/bin/etcdctl"}, [2]string{"etcdutl", "usr/local/bin/etcdutl"})
		}
		layer, err := programLayer(components, entries)
		if err != nil {
			return err
		}
		image, err := mutate.AppendLayers(static, layer)
		if err != nil {
			return err
		}
		config, err := image.ConfigFile()
		if err != nil {
			return err
		}
		config = config.DeepCopy()
		config.OS, config.Architecture = "linux", arch
		config.Config.Entrypoint = []string{"/" + component.target}
		config.Config.Cmd = nil
		image, err = mutate.ConfigFile(image, config)
		if err != nil {
			return err
		}
		images[component.reference] = image
	}
	proxyLayer, err := tarball.LayerFromFile(proxyRoot)
	if err != nil {
		return err
	}
	helper, err := mutate.AppendLayers(empty.Image, proxyLayer)
	if err != nil {
		return err
	}
	helperConfig, err := helper.ConfigFile()
	if err != nil {
		return err
	}
	helperConfig = helperConfig.DeepCopy()
	helperConfig.OS, helperConfig.Architecture = "linux", arch
	helperConfig.Config.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}
	helper, err = mutate.ConfigFile(helper, helperConfig)
	if err != nil {
		return err
	}
	images[storageHelperImage] = helper
	var receipts []string
	for reference, image := range images {
		filename := strings.NewReplacer("/", "_", ":", "_").Replace(reference) + ".tar"
		archivePath := filepath.Join(output, filename)
		if err := writeOCIArchive(archivePath, reference, image); err != nil {
			return err
		}
		digest, err := image.Digest()
		if err != nil {
			return err
		}
		receipt := reference + " " + digest.String()
		fmt.Println(receipt)
		receipts = append(receipts, receipt)
	}
	if err := os.WriteFile(filepath.Join(output, "default-storage.yaml"), []byte(defaultStorageManifest), 0644); err != nil {
		return err
	}
	sort.Strings(receipts)
	return os.WriteFile(filepath.Join(output, "preload-images.lock"), []byte(strings.Join(receipts, "\n")+"\n"), 0644)
}

func writeOCIArchive(path, reference string, image v1.Image) error {
	directory, err := os.MkdirTemp(filepath.Dir(path), ".oci-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(directory)
	index, err := layout.Write(directory, empty.Index)
	if err != nil {
		return err
	}
	if err := index.AppendImage(image, layout.WithAnnotations(map[string]string{
		"io.containerd.image.name":          reference,
		"org.opencontainers.image.ref.name": reference,
	})); err != nil {
		return err
	}
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	archive := tar.NewWriter(file)
	return errors.Join(archive.AddFS(os.DirFS(directory)), archive.Close(), file.Close())
}

func programLayer(directory string, entries [][2]string) (v1.Layer, error) {
	var data bytes.Buffer
	archive := tar.NewWriter(&data)
	for _, entry := range entries {
		file, err := os.Open(filepath.Join(directory, entry[0]))
		if err != nil {
			return nil, err
		}
		info, err := file.Stat()
		if err == nil {
			err = archive.WriteHeader(&tar.Header{Name: entry[1], Mode: 0755, Size: info.Size(), Typeflag: tar.TypeReg})
		}
		if err == nil {
			_, err = io.Copy(archive, file)
		}
		closeErr := file.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return tarball.LayerFromReader(&data)
}

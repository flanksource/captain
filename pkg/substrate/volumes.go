// Adds external volumes to an actor template, refusing what Substrate's validation refuses, so a
// bad volume is named before the template is sent.
package substrate

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	ateapipb "github.com/flanksource/captain/pkg/substrate/internal/ateapi"
)

// maxTemplateVolumes is the most volumes Substrate lets a template have.
const maxTemplateVolumes = 32

// volumeName is the form of a volume's name, a Kubernetes short name (a DNS label).
var volumeName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// addExternalVolumes adds volumes to template, each mounted by every one of its containers.
func addExternalVolumes(template *ateapipb.ActorTemplate, volumes []ExternalVolume) error {
	if len(template.GetVolumes())+len(volumes) > maxTemplateVolumes {
		return fmt.Errorf("%d volumes and %d external volumes are more than the %d volumes an actor template may have", len(template.GetVolumes()), len(volumes), maxTemplateVolumes)
	}
	taken := map[string]bool{}
	for _, volume := range template.GetVolumes() {
		taken[volume.GetName()] = true
	}
	for _, volume := range volumes {
		if err := volume.validate(taken); err != nil {
			return fmt.Errorf("external volume %q: %w", volume.Name, err)
		}
		taken[volume.Name] = true
		template.Volumes = append(template.Volumes, &ateapipb.Volume{Name: volume.Name, External: &ateapipb.ExternalVolumeSource{
			Template: &ateapipb.ExternalVolumeTemplate{CapacityBytes: volume.CapacityBytes, StorageClassName: volume.StorageClass},
		}})
		for _, container := range template.GetContainers() {
			if err := mountable(container, volume.MountPath); err != nil {
				return fmt.Errorf("external volume %q in container %q: %w", volume.Name, container.GetName(), err)
			}
			container.VolumeMounts = append(container.VolumeMounts, &ateapipb.VolumeMount{Name: volume.Name, MountPath: volume.MountPath})
		}
	}
	return nil
}

func (v ExternalVolume) validate(taken map[string]bool) error {
	switch {
	case !volumeName.MatchString(v.Name):
		return errors.New("a volume's name must be a DNS label: lowercase letters, digits and '-', at most 63")
	case taken[v.Name]:
		return errors.New("the template already has a volume of that name")
	case v.StorageClass == "":
		return errors.New("an external volume needs the StorageClass it is provisioned from")
	case v.CapacityBytes <= 0:
		return fmt.Errorf("capacity %d: an external volume needs a positive capacity", v.CapacityBytes)
	}
	return validMountPath(v.MountPath)
}

// mountable refuses mountPath where container already mounts a volume on it, under it or over it:
// Substrate mounts no volume onto another.
func mountable(container *ateapipb.Container, mountPath string) error {
	for _, mount := range container.GetVolumeMounts() {
		prior := mount.GetMountPath()
		if prior == mountPath || strings.HasPrefix(mountPath, prior+"/") || strings.HasPrefix(prior, mountPath+"/") {
			return fmt.Errorf("mount path %s must not nest under or over another mount (%s, volume %q)", mountPath, prior, mount.GetName())
		}
	}
	return nil
}

// mountPathBadSegment matches a "." or ".." segment.
var mountPathBadSegment = regexp.MustCompile(`(^|/)[.][.]?(/|$)`)

// validMountPath applies Substrate's rules for a volume mount's path (VolumeMount.mount_path).
func validMountPath(p string) error {
	bad := !strings.HasPrefix(p, "/") || len(p) == 1 || strings.HasSuffix(p, "/") ||
		strings.Contains(p, "//") || strings.Contains(p, ":") || mountPathBadSegment.MatchString(p) ||
		strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f })
	if bad {
		return fmt.Errorf("mount path %q must be a clean absolute Unix path: must start with '/', not be '/', and contain no ':', '..', '.', '//', trailing '/', or control characters", p)
	}
	reserved := p == "/dev"
	for _, dir := range []string{"/dev/pts", "/proc", "/sys"} {
		reserved = reserved || p == dir || strings.HasPrefix(p, dir+"/")
	}
	if reserved {
		return fmt.Errorf("mount path %q must not be /dev, and must not be /dev/pts, /proc, /sys, or a path under them", p)
	}
	return nil
}

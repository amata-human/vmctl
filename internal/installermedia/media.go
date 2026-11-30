// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package installermedia

import (
	"bytes"
	"debug/pe"
	"errors"
	"io"
	"os"

	filebackend "github.com/diskfs/go-diskfs/backend/file"
	"github.com/diskfs/go-diskfs/filesystem/fat32"
	"github.com/diskfs/go-diskfs/partition/gpt"
)

const (
	BootPath      = "/EFI/BOOT/BOOTAA64.EFI"
	requestPath   = "/NICO/REQUEST.JSON"
	markerPath    = "/NICO/MEDIA"
	marker        = "NICO-DPF-INSTALLER/1\n"
	partitionName = "NICO installer"
	MiB           = int64(1024 * 1024)
	maxMediaSize  = 4 * 1024 * MiB
	partitionLBA  = uint64(2048)
)

// CreateTemplate packages the existing self-contained ARM UKI without altering
// its kernel, initrd or command line. A blank template cannot authorize an OS
// installation: Prepare must add a valid request to a separate copy first.
func CreateTemplate(efiPath, outputPath string) (result error) {
	efi, err := os.Open(efiPath) // #nosec G304 -- The local packaging command explicitly selects the EFI input path; it is not a media-provided filename.
	if err != nil {
		return failure("installer EFI cannot be opened", err)
	}
	defer func() { result = errors.Join(result, closeResource(efi)) }()
	info, err := efi.Stat()
	if err != nil {
		return failure("installer EFI cannot be inspected", err)
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 2*1024*MiB {
		return invalid("installer EFI must be a regular file of at most 2 GiB")
	}
	if err := validateEFI(efi); err != nil {
		return err
	}
	// Leave room for FATs, directories and the bounded per-install request.
	espSize := max(64*MiB, (info.Size()+32*MiB+MiB-1)/MiB*MiB)
	return createOutput(outputPath, func(output *os.File) error {
		imageSize := espSize + 2*MiB
		if err := output.Truncate(imageSize); err != nil {
			return failure("installer template cannot be sized", err)
		}
		table := &gpt.Table{
			LogicalSectorSize: 512, PhysicalSectorSize: 512, ProtectiveMBR: true,
			Partitions: []*gpt.Partition{{
				Index: 1, Start: partitionLBA, End: partitionLBA + uint64(espSize/512) - 1, // #nosec G115 -- The validated positive EFI size yields an ESP between 64 MiB and 2080 MiB.
				Type: gpt.EFISystemPartition, Name: partitionName,
			}},
		}
		if err := table.Write(output, imageSize); err != nil {
			return failure("installer partition table cannot be written", err)
		}
		fs, err := fat32.Create(filebackend.New(output, false), espSize, int64(partitionLBA)*512, 512, "NICOINSTALL", true)
		if err != nil {
			return failure("installer EFI filesystem cannot be created", err)
		}
		for _, directory := range []string{"/EFI/BOOT", "/NICO"} {
			if err := fs.Mkdir(directory); err != nil {
				return failure("installer media directory cannot be created", err)
			}
		}
		if err := writeFile(fs, BootPath, efi); err != nil {
			return err
		}
		return writeFile(fs, markerPath, bytes.NewBufferString(marker))
	})
}

func validateEFI(source io.ReaderAt) (result error) {
	image, err := pe.NewFile(source)
	if err != nil {
		return failure("installer EFI cannot be decoded", err)
	}
	defer func() { result = errors.Join(result, closeResource(image)) }()
	header, ok := image.OptionalHeader.(*pe.OptionalHeader64)
	if image.Machine != pe.IMAGE_FILE_MACHINE_ARM64 || !ok || header.Subsystem != pe.IMAGE_SUBSYSTEM_EFI_APPLICATION {
		return invalid("installer must be an ARM64 EFI application")
	}
	for _, name := range []string{".linux", ".initrd"} {
		section := image.Section(name)
		if section == nil || section.Size == 0 {
			return invalid("installer EFI must contain its Linux kernel and initrd")
		}
	}
	return nil
}

// Prepare copies a static template and adds one request; neither existing
// output files nor the template are overwritten. Insertion and boot selection
// remain the BMC's responsibility, not this packaging library's.
func Prepare(templatePath, outputPath string, request Request) (result error) {
	raw, err := EncodeRequest(request)
	if err != nil {
		return err
	}
	template, err := os.Open(templatePath) // #nosec G304 -- The caller selects the local template; regular-file and maximum-size checks follow before copying.
	if err != nil {
		return failure("installer template cannot be opened", err)
	}
	defer func() { result = errors.Join(result, closeResource(template)) }()
	info, err := template.Stat()
	if err != nil {
		return failure("installer template cannot be inspected", err)
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxMediaSize {
		return invalid("installer template must be a regular file of at most 4 GiB")
	}
	return createOutput(outputPath, func(output *os.File) error {
		copied, err := io.Copy(output, io.LimitReader(template, info.Size()+1))
		if err != nil {
			return failure("installer template cannot be copied", err)
		}
		if copied != info.Size() {
			return invalid("installer template size changed while copying")
		}
		fs, found, err := openFilesystem(output, false)
		if err != nil {
			return err
		}
		if !found {
			return invalid("file is not a NICo installer template")
		}
		return writeFile(fs, requestPath, bytes.NewReader(raw))
	})
}

// ReadRequest reads the filesystem directly, without mounting it or executing
// media content. found is false for unrelated media, including legacy raw
// ConfigCd payloads; callers may retain their existing legacy reader.
func ReadRequest(path string) (request Request, found bool, result error) {
	file, err := os.Open(path) // #nosec G304 -- Callers select attached media or a private prepared-image path, never a filename from media contents.
	if err != nil {
		return Request{}, false, failure("provisioning medium cannot be opened", err)
	}
	defer func() { result = errors.Join(result, closeResource(file)) }()
	fs, found, err := openFilesystem(file, true)
	if err != nil || !found {
		return Request{}, found, err
	}
	raw, err := readFile(fs, requestPath, MaxRequestBytes)
	if err != nil {
		return Request{}, true, err
	}
	request, err = DecodeRequest(raw)
	return request, true, err
}

func openFilesystem(file *os.File, readOnly bool) (*fat32.FileSystem, bool, error) {
	signature := make([]byte, 8)
	if _, err := file.ReadAt(signature, 512); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, false, nil
		}
		return nil, false, failure("provisioning partition signature cannot be read", err)
	}
	if string(signature) != "EFI PART" {
		return nil, false, nil
	}
	table, err := gpt.Read(file, 512, 512)
	if err != nil {
		return nil, false, failure("provisioning partition table cannot be read", err)
	}
	var selected *gpt.Partition
	for _, partition := range table.Partitions {
		if partition.Name != partitionName {
			continue
		}
		if selected != nil || partition.Type != gpt.EFISystemPartition ||
			partition.Start != partitionLBA || partition.End < partition.Start ||
			partition.End >= uint64(maxMediaSize/512) {
			return nil, true, invalid("installer EFI partition is invalid or duplicated")
		}
		selected = partition
	}
	if selected == nil {
		return nil, false, nil
	}
	fs, err := fat32.Read(filebackend.New(file, readOnly), int64(selected.End-selected.Start+1)*512, int64(selected.Start)*512, 512) // #nosec G115 -- The selected partition starts at partitionLBA, ends after it, and is bounded by maxMediaSize above.
	if err != nil {
		return nil, true, failure("installer EFI filesystem cannot be read", err)
	}
	raw, err := readFile(fs, markerPath, len(marker))
	if err != nil {
		return nil, true, err
	}
	if string(raw) != marker {
		return nil, true, invalid("installer media format is not supported")
	}
	return fs, true, nil
}

func readFile(fs *fat32.FileSystem, path string, limit int) (raw []byte, result error) {
	file, err := fs.OpenFile(path, os.O_RDONLY)
	if err != nil {
		return nil, failure("required installer media file cannot be opened", err)
	}
	defer func() { result = errors.Join(result, closeResource(file)) }()
	raw, err = io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, failure("installer media file cannot be read", err)
	}
	if len(raw) > limit {
		return nil, invalid("installer media file exceeds its size limit")
	}
	return raw, nil
}

func writeFile(fs *fat32.FileSystem, path string, source io.Reader) (result error) {
	file, err := fs.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_RDWR)
	if err != nil {
		return failure("installer media file cannot be created", err)
	}
	defer func() { result = errors.Join(result, closeResource(file)) }()
	if _, err := io.Copy(file, source); err != nil {
		return failure("installer media file cannot be written", err)
	}
	return nil
}

func createOutput(path string, write func(*os.File) error) (result error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600) // #nosec G304 -- The caller explicitly selects the output; O_EXCL and mode 0600 prevent replacing an existing file.
	if err != nil {
		return failure("installer media output cannot be created", err)
	}
	defer func() {
		result = errors.Join(result, closeResource(file))
		if result != nil {
			if err := os.Remove(path); err != nil {
				result = errors.Join(result, failure("partial installer media cannot be removed", err))
			}
		}
	}()
	if err := write(file); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return failure("installer media output cannot be synchronized", err)
	}
	return nil
}

func closeResource(resource io.Closer) error {
	if err := resource.Close(); err != nil {
		return failure("installer media resource cannot be closed", err)
	}
	return nil
}

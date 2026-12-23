package storage

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var requiredSubfolders = []string{
	"Photos",
	"Videos",
	"Audio",
	"Archives",
	filepath.Join("Documents", "PDF"),
	filepath.Join("Documents", "Word"),
	filepath.Join("Documents", "Excel"),
	filepath.Join("Documents", "PowerPoint"),
	filepath.Join("Documents", "Text"),
	filepath.Join("Documents", "Other"),
	"Apps",
	"Update Programs",
	"Others",
	"Folders",
}

func EnsureFolderStructure(rootDir string) error {
	if err := os.MkdirAll(rootDir, 0755); err != nil {
		return fmt.Errorf("unable to create QuickDrop root folder: %w", err)
	}
	for _, sub := range requiredSubfolders {
		if err := os.MkdirAll(filepath.Join(rootDir, sub), 0755); err != nil {
			return fmt.Errorf("unable to create folder %s: %w", sub, err)
		}
	}
	return nil
}

func SanitizeFilename(name string) string {
	invalid := []string{"<", ">", ":", `"`, "|", "?", "*"}
	out := name
	for _, ch := range invalid {
		out = strings.ReplaceAll(out, ch, "_")
	}
	out = strings.TrimSpace(out)
	out = strings.TrimRight(out, ".")
	if out == "" {
		return "unnamed_file"
	}
	return out
}

func SanitizeRelativePath(rel string) string {
	cleaned := filepath.Clean(strings.ReplaceAll(rel, "\\", "/"))
	parts := strings.Split(filepath.ToSlash(cleaned), "/")
	safeParts := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			continue
		}
		safeParts = append(safeParts, SanitizeFilename(p))
	}
	return filepath.Join(safeParts...)
}

func CategorySubfolder(filename string) string {
	ext := strings.ToLower(filepath.Ext(filename))
	switch ext {
	case ".jpg", ".jpeg", ".png", ".webp", ".heic", ".heif", ".gif", ".bmp", ".svg", ".raw", ".dng":
		return "Photos"
	case ".mp4", ".mkv", ".mov", ".avi", ".webm", ".3gp", ".flv", ".wmv", ".m4v":
		return "Videos"
	case ".mp3", ".wav", ".m4a", ".flac", ".ogg", ".aac", ".wma", ".opus":
		return "Audio"
	case ".zip", ".rar", ".7z", ".tar", ".gz", ".bz2", ".xz":
		return "Archives"
	case ".pdf":
		return filepath.Join("Documents", "PDF")
	case ".doc", ".docx", ".odt":
		return filepath.Join("Documents", "Word")
	case ".xls", ".xlsx", ".csv", ".ods":
		return filepath.Join("Documents", "Excel")
	case ".ppt", ".pptx", ".odp":
		return filepath.Join("Documents", "PowerPoint")
	case ".txt", ".md", ".json", ".xml", ".rtf", ".log", ".yaml", ".yml":
		return filepath.Join("Documents", "Text")
	case ".epub", ".mobi", ".pages", ".numbers", ".key":
		return filepath.Join("Documents", "Other")
	case ".apk", ".xapk", ".apks", ".aab":
		return "Apps"
	case ".exe", ".msi", ".msix", ".appx", ".bat", ".cmd", ".ps1", ".vbs", ".reg", ".cab", ".iso", ".dmg", ".pkg", ".deb", ".rpm", ".appimage":
		return "Update Programs"
	default:
		return "Others"
	}
}

func ResolveDestination(rootDir, filename, relPath string, isFolder, autoOrganize bool, duplicatePolicy string) (string, error) {
	var targetPath string
	if isFolder && relPath != "" {
		safeRel := SanitizeRelativePath(relPath)
		if safeRel == "" {
			safeRel = SanitizeFilename(filename)
		}
		targetPath = filepath.Join(rootDir, "Folders", safeRel)
	} else {
		safeName := SanitizeFilename(filename)
		if autoOrganize {
			targetPath = filepath.Join(rootDir, CategorySubfolder(safeName), safeName)
		} else {
			targetPath = filepath.Join(rootDir, safeName)
		}
	}

	if err := os.MkdirAll(filepath.Dir(targetPath), 0755); err != nil {
		return "", fmt.Errorf("failed to create destination directory: %w", err)
	}

	if _, err := os.Stat(targetPath); err == nil {
		switch duplicatePolicy {
		case "overwrite":
			return targetPath, nil
		case "skip":
			return "", fmt.Errorf("file already exists and duplicate policy is set to Skip")
		default:
			ext := filepath.Ext(targetPath)
			base := strings.TrimSuffix(targetPath, ext)
			for i := 1; i < 10000; i++ {
				candidate := fmt.Sprintf("%s (%d)%s", base, i, ext)
				if _, statErr := os.Stat(candidate); os.IsNotExist(statErr) {
					return candidate, nil
				}
			}
		}
	}

	return targetPath, nil
}

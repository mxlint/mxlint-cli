package mpr

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"go.mongodb.org/mongo-driver/bson"
	"gopkg.in/yaml.v3"

	_ "github.com/glebarez/go-sqlite"
)

const (
	// Windows is most restrictive at 260 chars
	MaxPathLength = 260

	// Reserve space for base directory and separators
	// This leaves room for output directory path
	SafePathBuffer = 60

	// Maximum safe path length for generated content
	MaxSafePath = MaxPathLength - SafePathBuffer // 200 chars

	// Per-component limit - filename or foldername can be at most 50 characters long
	MaxComponentLength = 50

	// Bump this when YAML rendering semantics change.
	persistentYAMLCacheVersion = "v1"
)

var persistentYAMLCacheSettings = struct {
	mu      sync.RWMutex
	baseDir string
	enabled bool
}{
	enabled: true,
}

func SetPersistentYAMLCacheDirectory(path string) {
	persistentYAMLCacheSettings.mu.Lock()
	defer persistentYAMLCacheSettings.mu.Unlock()
	persistentYAMLCacheSettings.baseDir = strings.TrimSpace(path)
}

func SetPersistentYAMLCacheEnabled(enabled bool) {
	persistentYAMLCacheSettings.mu.Lock()
	defer persistentYAMLCacheSettings.mu.Unlock()
	persistentYAMLCacheSettings.enabled = enabled
}

func getPersistentYAMLCacheSettings() (string, bool) {
	persistentYAMLCacheSettings.mu.RLock()
	defer persistentYAMLCacheSettings.mu.RUnlock()
	return persistentYAMLCacheSettings.baseDir, persistentYAMLCacheSettings.enabled
}

func ExportModel(inputDirectory string, outputDirectory string, raw bool, appstore bool, filter string) error {
	if err := os.MkdirAll(outputDirectory, 0755); err != nil {
		return fmt.Errorf("error creating output directory: %v", err)
	}

	log.Infof("Exporting to %s", outputDirectory)

	mprPath, err := getMprPath(inputDirectory)
	if err != nil {
		return fmt.Errorf("error finding MPR file: %v", err)
	}
	if mprPath == "" {
		return fmt.Errorf("no MPR file found in directory: %s", inputDirectory)
	}

	plan, err := buildExportPlan(inputDirectory, mprPath)
	if err != nil {
		return fmt.Errorf("error building export plan: %v", err)
	}
	defer func() {
		if closeErr := plan.Close(); closeErr != nil {
			log.Warnf("Error closing export resources: %v", closeErr)
		}
	}()
	modules := plan.Modules

	if err := exportMetadata(mprPath, outputDirectory, modules); err != nil {
		return fmt.Errorf("error exporting metadata: %v", err)
	}

	exportedCount := 0
	if filter != "^Metadata$" {
		exportedCount, err = exportDocumentsFromPlan(plan, outputDirectory, raw, filter)
		if err != nil {
			return fmt.Errorf("error exporting units: %v", err)
		}
	}

	if !appstore {
		if err := removeAppstoreModules(outputDirectory, modules); err != nil {
			return fmt.Errorf("error removing appstore modules: %v", err)
		}
	}

	if exportedCount > 0 {
		if err := generateAppYaml(outputDirectory, plan.pathMapSnapshot()); err != nil {
			return fmt.Errorf("error generating app.yaml: %v", err)
		}
	}

	log.Infof("Completed model export")
	return nil
}

func getMprVersion(MPRFilePath string) (int, error) {

	db, err := sql.Open("sqlite", MPRFilePath)
	if err != nil {
		return -1, err
	}
	defer db.Close()

	rows, err := db.Query("SELECT _FormatVersion FROM _MetaData")
	if err != nil {
		return 1, nil
	}

	defer rows.Close()

	if !rows.Next() {
		return -1, fmt.Errorf("no metadata found")
	}

	var FormatVersion string
	if err := rows.Scan(&FormatVersion); err != nil {
		return -1, fmt.Errorf("error reading _formatVersion from metadata: %v", err)
	}

	if strings.Compare(FormatVersion, "2") == 0 {
		return 2, nil
	} else {
		return 1, nil
	}
}

func exportMetadata(mprPath string, outputDirectory string, modules []MxModule) error {
	mprVersion, err := getMprVersion(mprPath)
	if err != nil {
		return fmt.Errorf("error getting mpr version: %v", err)
	}

	log.Infof("MPR version detected: %d", mprVersion)

	db, err := sql.Open("sqlite", mprPath)
	if err != nil {
		return err
	}
	defer db.Close()

	rows, err := db.Query("SELECT _ProductVersion, _BuildVersion FROM _MetaData")

	if err != nil {
		return fmt.Errorf("error querying units: %v", err)
	}

	log.Debugf("Exporting metadata")
	defer rows.Close()

	if !rows.Next() {
		return fmt.Errorf("no metadata found")
	}

	var productVersion, buildVersion string
	if err := rows.Scan(&productVersion, &buildVersion); err != nil {
		return fmt.Errorf("error scanning metadata: %v", err)
	}

	// create metadata object
	sortedModules := append([]MxModule(nil), modules...)
	sort.Slice(sortedModules, func(i, j int) bool {
		left := strings.ToLower(sortedModules[i].Name)
		right := strings.ToLower(sortedModules[j].Name)
		if left == right {
			if sortedModules[i].Name == sortedModules[j].Name {
				return sortedModules[i].ID < sortedModules[j].ID
			}
			return sortedModules[i].Name < sortedModules[j].Name
		}
		return left < right
	})
	metadataObj := MxMetadata{
		ProductVersion: productVersion,
		BuildVersion:   buildVersion,
		Modules:        sortedModules,
	}

	// write metadata to file
	metadataYAML, err := yaml.Marshal(metadataObj)
	if err != nil {
		return fmt.Errorf("error marshaling metadata: %v", err)
	}

	if _, err := os.Stat(outputDirectory); os.IsNotExist(err) {
		if err := os.MkdirAll(outputDirectory, 0755); err != nil {
			return fmt.Errorf("error creating directory: %v", err)
		}
	}
	metadataFileName := filepath.Join(outputDirectory, "Metadata.yaml")

	if err := os.WriteFile(metadataFileName, metadataYAML, 0644); err != nil {
		return fmt.Errorf("error writing metadata file: %v", err)
	}

	return nil

}

func getMxModules(units []MxUnit) []MxModule {
	modules := make([]MxModule, 0)
	for _, unit := range units {
		if unit.ContainmentName == "Modules" {
			name, ok := unit.Contents["Name"].(string)
			if !ok {
				log.Warningf("Skipping module unit %s: missing or non-string Name", unit.UnitID)
				continue
			}
			fromAppStore, _ := unit.Contents["FromAppStore"].(bool)
			appStoreVersion, _ := unit.Contents["AppStoreVersion"].(string)
			appStoreGuid, _ := unit.Contents["AppStoreGuid"].(string)
			appStoreVersionGuid, _ := unit.Contents["AppStoreVersionGuid"].(string)
			appStorePackageId, _ := unit.Contents["AppStorePackageId"].(string)
			myModule := MxModule{
				Name:                name,
				ID:                  unit.UnitID,
				FromAppStore:        fromAppStore,
				AppStoreVersion:     appStoreVersion,
				AppStoreGuid:        appStoreGuid,
				AppStoreVersionGuid: appStoreVersionGuid,
				AppStorePackageId:   appStorePackageId,
			}
			modules = append(modules, myModule)
		}
	}
	return modules
}

func getMxFolders(units []MxUnit) ([]MxFolder, error) {
	var folders []MxFolder
	for _, unit := range units {
		if unit.ContainmentName == "Folders" || unit.ContainmentName == "Modules" {
			log.Debugf("Unit: %v", unit.ContainmentName)
			name, ok := unit.Contents["Name"].(string)
			if !ok {
				log.Warningf("Skipping folder/module unit %s: missing or non-string Name", unit.UnitID)
				continue
			}
			myFolder := MxFolder{
				Name:     name,
				ID:       unit.UnitID,
				ParentID: unit.ContainerID,
			}
			folders = append(folders, myFolder)
		} else if unit.ContainmentName == "" {
			myFolder := MxFolder{
				Name:     "",
				ID:       unit.UnitID,
				ParentID: unit.ContainerID,
			}
			folders = append(folders, myFolder)
		}
	}

	folderMap := make(map[string]*MxFolder)
	for i := range folders {
		folderMap[folders[i].ID] = &folders[i]
	}

	for i, folder := range folders {
		if parent, exists := folderMap[folder.ParentID]; exists && folder.ParentID != folder.ID {
			folders[i].Parent = parent
		}
	}

	return folders, nil
}

func getMxDocumentPathRecursive(folder MxFolder, depth int) string {
	if depth == 0 {
		return ""
	}
	if folder.Parent == nil {
		return sanitizePathComponent(folder.Name)
	}
	// Mendix document paths are logical (slash-separated), not OS paths.
	return filepath.ToSlash(filepath.Join(
		getMxDocumentPathRecursive(*folder.Parent, depth-1),
		sanitizePathComponent(folder.Name),
	))
}

func getMxDocumentPath(containerID string, folders []MxFolder) string {
	for _, folder := range folders {
		if folder.ID == containerID {
			return getMxDocumentPathRecursive(folder, 10)
		}
	}
	return ""
}

func getMxDocumentOriginalPathRecursive(folder MxFolder, depth int) string {
	if depth == 0 {
		return ""
	}
	if folder.Parent == nil {
		return folder.Name
	}
	parent := getMxDocumentOriginalPathRecursive(*folder.Parent, depth-1)
	if parent == "" {
		return folder.Name
	}
	if folder.Name == "" {
		return parent
	}
	return filepath.ToSlash(filepath.Join(parent, folder.Name))
}

func getMxDocumentOriginalPath(containerID string, folders []MxFolder) string {
	for _, folder := range folders {
		if folder.ID == containerID {
			return getMxDocumentOriginalPathRecursive(folder, 10)
		}
	}
	return ""
}

func originalFilename(name, typ string) string {
	if name == "" {
		return typ + ".yaml"
	}
	return name + "." + typ + ".yaml"
}

func originalDocumentRelativePath(originalFolderPath, name, typ string) string {
	fname := originalFilename(name, typ)
	if originalFolderPath == "" {
		return filepath.ToSlash(fname)
	}
	return filepath.ToSlash(filepath.Join(originalFolderPath, fname))
}

// sanitizePathComponent sanitizes a single path component (folder or file name) by replacing
// characters that are invalid in file systems with underscores
func sanitizePathComponent(name string) string {
	if name == "" {
		return name
	}

	// Characters that are invalid in Windows: < > : " / \ | ? *
	// Also handle control characters and other problematic characters
	invalidChars := []string{"<", ">", ":", "\"", "/", "\\", "|", "?", "*", ".."}

	sanitized := name
	for _, char := range invalidChars {
		sanitized = strings.ReplaceAll(sanitized, char, "_")
	}

	// Replace control characters (ASCII 0-31) and DEL (127)
	// Also replace newlines, carriage returns, tabs, and null bytes
	result := strings.Builder{}
	for _, r := range sanitized {
		if r < 32 || r == 127 {
			result.WriteRune('_')
		} else {
			result.WriteRune(r)
		}
	}
	sanitized = result.String()

	// Trim leading/trailing spaces and dots (problematic on Windows)
	sanitized = strings.Trim(sanitized, " .")

	// If the name is now empty after trimming, use a default
	if sanitized == "" {
		sanitized = "unnamed"
	}

	// Check for Windows reserved names (CON, PRN, AUX, NUL, COM1-9, LPT1-9)
	// These are case-insensitive on Windows
	upper := strings.ToUpper(sanitized)
	reservedNames := []string{"CON", "PRN", "AUX", "NUL"}
	for _, reserved := range reservedNames {
		if upper == reserved {
			sanitized = "_" + sanitized
			break
		}
	}
	// Check COM1-COM9 and LPT1-LPT9
	if len(upper) == 4 {
		prefix := upper[:3]
		if (prefix == "COM" || prefix == "LPT") && upper[3] >= '1' && upper[3] <= '9' {
			sanitized = "_" + sanitized
		}
	}

	// Enforce maximum component length
	if len(sanitized) > MaxComponentLength {
		sanitized = truncatePathComponent(sanitized, MaxComponentLength)
	}

	return sanitized
}

// sanitizePath sanitizes a full path by sanitizing each component.
// Paths are treated as slash-separated Mendix/logical paths on all platforms.
func sanitizePath(path string) string {
	path = filepath.ToSlash(path)
	if path == "" {
		return ""
	}

	components := strings.Split(path, "/")
	for i, component := range components {
		components[i] = sanitizePathComponent(component)
	}
	return strings.Join(components, "/")
}

// truncatePathComponent truncates a path component to maxLen while maintaining uniqueness
// If truncation is needed, uses format: first 20 chars + "_TRUNCATED_" + 5 char hash + "_" + last 13 chars
func truncatePathComponent(name string, maxLen int) string {
	if len(name) <= maxLen {
		return name
	}

	// Create a 5 character hash of the full name for uniqueness
	hash := sha256.Sum256([]byte(name))
	hashStr := hex.EncodeToString(hash[:])[:5] // Use first 5 chars of hash

	// Format: first 20 chars + "_TRUNCATED_" + 5 char hash + "_" + last 13 chars
	// Total length: 20 + 11 + 5 + 1 + 13 = 50 characters
	const prefixLen = 20
	const suffixLen = 13
	const truncateMarker = "_TRUNCATED_"

	// If name is too short to extract meaningful prefix/suffix, adjust accordingly
	if len(name) < prefixLen+suffixLen {
		// For very short names that still exceed maxLen (edge case)
		if len(name) <= maxLen {
			return name
		}
		// Use what we have - take as much prefix as possible
		availablePrefix := min(prefixLen, len(name))
		return name[:availablePrefix] + truncateMarker + hashStr
	}

	// Standard truncation: first 20 + marker + hash + _ + last 13
	prefix := name[:prefixLen]
	suffix := name[len(name)-suffixLen:]

	return prefix + truncateMarker + hashStr + "_" + suffix
}

// min returns the minimum of two integers
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// max returns the maximum of two integers
func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// validatePathLength checks if the full path would exceed limits and adjusts if needed
func validatePathLength(basePath string, relativePath string, filename string) (string, string, error) {
	relativePath = filepath.ToSlash(relativePath)
	fullPath := filepath.Join(basePath, filepath.FromSlash(relativePath), filename)

	if len(fullPath) <= MaxSafePath {
		return relativePath, filename, nil
	}

	// Path is too long, need to adjust
	log.Warnf("Path exceeds safe length (%d chars): %s", len(fullPath), fullPath)

	// Strategy: Truncate path components starting from the deepest
	components := strings.Split(relativePath, "/")

	// Calculate how much we need to save
	excess := len(fullPath) - MaxSafePath

	// Try to shorten components from the end (deepest folders)
	for i := len(components) - 1; i >= 0 && excess > 0; i-- {
		oldLen := len(components[i])

		// Only truncate if component is longer than MaxComponentLength
		if oldLen > MaxComponentLength {
			components[i] = truncatePathComponent(components[i], MaxComponentLength)
			excess -= (oldLen - len(components[i]))
		}
	}

	// If still too long, truncate the filename
	if excess > 0 {
		oldFilenameLen := len(filename)
		if oldFilenameLen > MaxComponentLength {
			filename = truncatePathComponent(filename, MaxComponentLength)
			excess -= (oldFilenameLen - len(filename))
		}
	}

	newRelativePath := strings.Join(components, "/")
	newFullPath := filepath.Join(basePath, filepath.FromSlash(newRelativePath), filename)

	log.Warnf("Adjusted path from %d to %d chars", len(fullPath), len(newFullPath))

	return newRelativePath, filename, nil
}

func getMxDocuments(units []MxUnit, folders []MxFolder) ([]MxDocument, error) {
	var documents []MxDocument
	documentTypes := []string{"ProjectDocuments", "DomainModel", "ModuleSettings", "ModuleSecurity", "Documents"}

	for _, unit := range units {
		if Contains(documentTypes, unit.ContainmentName) {
			log.Debugf("Unit: %v", unit.ContainmentName)
			name, _ := unit.Contents["Name"].(string)
			docType, ok := unit.Contents["$Type"].(string)
			if !ok || docType == "" {
				log.Warningf("Skipping document unit %s: missing or non-string $Type", unit.UnitID)
				continue
			}

			myDocument := MxDocument{
				Name:               name,
				Type:               docType,
				Path:               getMxDocumentPath(unit.ContainerID, folders),
				OriginalFolderPath: getMxDocumentOriginalPath(unit.ContainerID, folders),
				Attributes:         unit.Contents,
				ContentsHash:       unit.ContentsHash,
			}

			if docType == microflowDocumentType {
				addMicroflowPseudocode(myDocument.Name, unit.Contents)
			}
			documents = append(documents, myDocument)
		}
	}
	log.Infof("Found %d documents", len(documents))
	return documents, nil
}

func exportUnits(inputDirectory string, outputDirectory string, raw bool, filter string) (int, map[string]string, error) {
	log.Debugf("Exporting units from %s to %s", inputDirectory, outputDirectory)

	units, err := getMxUnits(inputDirectory)
	if err != nil {
		log.Errorf("Error getting units: %v", err)
		return 0, nil, fmt.Errorf("error getting units: %v", err)
	}
	return exportUnitsFromLoadedUnits(units, outputDirectory, raw, filter)
}

func exportUnitsFromLoadedUnits(units []MxUnit, outputDirectory string, raw bool, filter string) (int, map[string]string, error) {
	folders, err := getMxFolders(units)
	if err != nil {
		return 0, nil, fmt.Errorf("error getting folders: %v", err)
	}
	documents, err := getMxDocuments(units, folders)
	if err != nil {
		return 0, nil, fmt.Errorf("error getting documents: %v", err)
	}

	// Compile the filter regex if provided
	var filterRegex *regexp.Regexp
	if filter != "" {
		filterRegex, err = regexp.Compile(filter)
		if err != nil {
			return 0, nil, fmt.Errorf("invalid filter regex pattern: %v", err)
		}
		log.Infof("Applying filter: %s", filter)
	}

	pathMap := make(map[string]string)
	exportedCount := 0
	for _, document := range documents {
		// Apply filter if provided
		if filterRegex != nil {
			if !filterRegex.MatchString(document.Name) {
				log.Debugf("Skipping document '%s' (does not match filter)", document.Name)
				continue
			}
		}
		// write document
		// Sanitize the document path to handle invalid characters
		sanitizedPath := sanitizePath(document.Path)
		if sanitizedPath != document.Path {
			log.Warnf("Sanitized path: '%s' -> '%s'", document.Path, sanitizedPath)
		}

		// Sanitize the document name to handle invalid characters
		sanitizedName := sanitizePathComponent(document.Name)
		sanitizedType := sanitizePathComponent(document.Type)
		if sanitizedName != document.Name || sanitizedType != document.Type {
			log.Debugf("Sanitized name: '%s' -> '%s', type: '%s' -> '%s'", document.Name, sanitizedName, document.Type, sanitizedType)
		}

		fname := fmt.Sprintf("%s.%s.yaml", sanitizedName, sanitizedType)
		if document.Name == "" {
			fname = fmt.Sprintf("%s.yaml", sanitizedType)
		}

		// Validate and adjust path length to prevent exceeding OS limits
		adjustedPath, adjustedFilename, err := validatePathLength(outputDirectory, sanitizedPath, fname)
		if err != nil {
			return 0, nil, fmt.Errorf("error adjusting path length: %v", err)
		}

		directory := filepath.Join(outputDirectory, adjustedPath)

		// ensure directory exists
		if _, err := os.Stat(directory); os.IsNotExist(err) {
			if err := os.MkdirAll(directory, 0755); err != nil {
				return 0, nil, fmt.Errorf("error creating directory: %v", err)
			}
		}

		attributes := cleanData(document.Attributes, raw)
		outPath := filepath.Join(directory, adjustedFilename)
		err = writeFileWithPersistentCache(outPath, attributes, document.ContentsHash, raw)
		if err != nil {
			log.Errorf("Error writing file: %v", err)
			return 0, nil, err
		}
		relPath := filepath.ToSlash(filepath.Join(adjustedPath, adjustedFilename))
		pathMap[relPath] = originalDocumentRelativePath(document.OriginalFolderPath, document.Name, document.Type)
		exportedCount++
	}

	if filterRegex != nil {
		log.Infof("Exported %d documents matching filter (out of %d total)", exportedCount, len(documents))
	}

	return exportedCount, pathMap, nil

}

func writeFile(filepath string, contents map[string]interface{}) error {
	log.Debugf("Writing file %s", filepath)
	yamlstring, err := renderYAML(contents)
	if err != nil {
		return err
	}

	if err := os.WriteFile(filepath, yamlstring, 0644); err != nil {
		return fmt.Errorf("error writing file: %v", err)
	}
	return nil
}

func renderYAML(contents map[string]interface{}) ([]byte, error) {
	normalizeMultilineValuesInPlace(contents)
	yamlstring, err := yaml.Marshal(contents)
	if err != nil {
		return nil, fmt.Errorf("error marshaling: %v", err)
	}
	return yamlstring, nil
}

func writeFileWithPersistentCache(filepath string, contents map[string]interface{}, contentsHash string, raw bool) error {
	log.Debugf("Writing file %s", filepath)
	_, cacheEnabled := getPersistentYAMLCacheSettings()
	if !cacheEnabled {
		return writeFile(filepath, contents)
	}

	// Fallback for content without a hash (e.g. MPR v1 path).
	if strings.TrimSpace(contentsHash) == "" {
		return writeFile(filepath, contents)
	}

	cachedYAML, found, err := readYAMLFromPersistentCache(contentsHash, raw)
	if err != nil {
		return err
	}
	var yamlstring []byte
	if found {
		yamlstring = cachedYAML
	} else {
		yamlstring, err = renderYAML(contents)
		if err != nil {
			return err
		}
		if err := writeYAMLToPersistentCache(contentsHash, raw, yamlstring); err != nil {
			log.Debugf("Could not persist YAML cache for hash %s: %v", contentsHash, err)
		}
	}

	if unchanged, err := outputFileMatches(filepath, yamlstring); err != nil {
		return err
	} else if unchanged {
		return nil
	}

	if err := os.WriteFile(filepath, yamlstring, 0644); err != nil {
		return fmt.Errorf("error writing file: %v", err)
	}
	return nil
}

func outputFileMatches(path string, content []byte) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	if info.Size() != int64(len(content)) {
		return false, nil
	}
	existing, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	return bytes.Equal(existing, content), nil
}

func getPersistentYAMLCacheDir() string {
	configured, _ := getPersistentYAMLCacheSettings()
	return strings.TrimSpace(configured)
}

func getPersistentYAMLCachePath(contentsHash string, raw bool) string {
	cacheKey := fmt.Sprintf("%s|raw=%t|%s", persistentYAMLCacheVersion, raw, contentsHash)
	sum := sha256.Sum256([]byte(cacheKey))
	return filepath.Join(getPersistentYAMLCacheDir(), hex.EncodeToString(sum[:])+".yaml")
}

func readYAMLFromPersistentCache(contentsHash string, raw bool) ([]byte, bool, error) {
	cacheDir := getPersistentYAMLCacheDir()
	if cacheDir == "" {
		return nil, false, nil
	}
	cachePath := getPersistentYAMLCachePath(contentsHash, raw)
	data, err := os.ReadFile(cachePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("error reading persistent YAML cache: %v", err)
	}
	return data, true, nil
}

func writeYAMLToPersistentCache(contentsHash string, raw bool, data []byte) error {
	cacheDir := getPersistentYAMLCacheDir()
	if cacheDir == "" {
		return nil
	}
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		return fmt.Errorf("error creating persistent YAML cache directory: %v", err)
	}
	cachePath := getPersistentYAMLCachePath(contentsHash, raw)
	if err := os.WriteFile(cachePath, data, 0644); err != nil {
		return fmt.Errorf("error writing persistent YAML cache file: %v", err)
	}
	return nil
}

type doubleQuotedMultilineString string

func (s doubleQuotedMultilineString) MarshalYAML() (interface{}, error) {
	return &yaml.Node{
		Kind:  yaml.ScalarNode,
		Tag:   "!!str",
		Value: string(s),
		Style: yaml.DoubleQuotedStyle,
	}, nil
}

type literalBlockMultilineString string

func (s literalBlockMultilineString) MarshalYAML() (interface{}, error) {
	return &yaml.Node{
		Kind:  yaml.ScalarNode,
		Tag:   "!!str",
		Value: string(s),
		Style: yaml.LiteralStyle,
	}, nil
}

// normalizeMultilineValuesInPlace normalizes indentation in multiline string
// values recursively, modifying maps and slices in-place rather than
// allocating copies.
func normalizeMultilineValuesInPlace(v interface{}) {
	switch value := v.(type) {
	case bson.M:
		for k, item := range value {
			value[k] = normalizeMultilineValue(item)
		}
	case map[string]interface{}:
		for k, item := range value {
			value[k] = normalizeMultilineValue(item)
		}
	case []interface{}:
		for i, item := range value {
			value[i] = normalizeMultilineValue(item)
		}
	}
}

func normalizeMultilineValue(v interface{}) interface{} {
	switch value := v.(type) {
	case bson.M:
		normalizeMultilineValuesInPlace(value)
		return value
	case map[string]interface{}:
		normalizeMultilineValuesInPlace(value)
		return value
	case []interface{}:
		normalizeMultilineValuesInPlace(value)
		return value
	case []bson.M:
		for _, item := range value {
			normalizeMultilineValuesInPlace(item)
		}
		return value
	case []map[string]interface{}:
		for _, item := range value {
			normalizeMultilineValuesInPlace(item)
		}
		return value
	case string:
		normalized := normalizeMultilineString(value)
		if strings.Contains(normalized, "\n") {
			normalized = strings.TrimLeft(normalized, "\n")
			if !strings.Contains(normalized, "\n") {
				return normalized
			}
			if startsWithWhitespace(normalized) {
				return doubleQuotedMultilineString(normalized)
			}
			return literalBlockMultilineString(normalized)
		}
		return normalized
	default:
		return v
	}
}

func startsWithWhitespace(value string) bool {
	if value == "" {
		return false
	}
	first := value[0]
	return first == ' ' || first == '\t'
}

func normalizeMultilineString(value string) string {
	if !strings.Contains(value, "\n") {
		return value
	}

	lines := strings.Split(value, "\n")
	minIndent := -1
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		indent := countLeadingWhitespace(line)
		if minIndent == -1 || indent < minIndent {
			minIndent = indent
		}
	}

	if minIndent <= 0 {
		return value
	}

	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		lines[i] = line[minIndent:]
	}

	return strings.Join(lines, "\n")
}

func countLeadingWhitespace(line string) int {
	count := 0
	for _, r := range line {
		if r == ' ' || r == '\t' {
			count++
			continue
		}
		break
	}
	return count
}

func getMxUnits(inputDirectory string) ([]MxUnit, error) {
	mprPath, err := getMprPath(inputDirectory)
	if err != nil {
		log.Errorf("Error getting MPR path: %v", err)
		return nil, err
	}
	mprVersion, err := getMprVersion(mprPath)
	if err != nil {
		log.Errorf("Error getting MPR version: %v", err)
		return nil, err
	}

	log.Debugf("MPR version: %d", mprVersion)
	if mprVersion == 2 {
		return readMxUnitsV2(inputDirectory)
	} else {
		return readMxUnitsV1(inputDirectory)
	}
}

// removeAppstoreModules removes appstore modules from the temporary directory
func removeAppstoreModules(tmpDir string, modules []MxModule) error {
	for _, module := range modules {
		// Check if module is an appstore module by looking at its attributes
		if isAppstoreModule(module) {
			moduleDir := filepath.Join(tmpDir, module.Name)
			log.Warnf("Ignoring appstore module: %s", moduleDir)
			if err := os.RemoveAll(moduleDir); err != nil {
				return fmt.Errorf("error removing appstore module %s: %v", module.Name, err)
			}
		}
	}
	return nil
}

func isAppstoreModule(module MxModule) bool {
	return module.FromAppStore
}

// syncDirectories synchronizes the contents of src to dst
func syncDirectories(src, dst string) error {
	// Create destination directory if it doesn't exist
	if err := os.MkdirAll(dst, 0755); err != nil {
		return fmt.Errorf("failed to create destination directory: %v", err)
	}

	// Walk through the source directory
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// Calculate the relative path from the source root
		relPath, err := filepath.Rel(src, path)
		if err != nil {
			return fmt.Errorf("failed to get relative path: %v", err)
		}

		// Skip the root directory
		if relPath == "." {
			return nil
		}

		// Calculate the destination path
		dstPath := filepath.Join(dst, relPath)

		// If it's a directory, create it in the destination
		if info.IsDir() {
			return os.MkdirAll(dstPath, info.Mode())
		}

		// Copy the file
		return copyFile(path, dstPath, info.Mode())
	})
}

// copyFile copies a single file from src to dst
func copyFile(src, dst string, mode os.FileMode) error {
	// Skip rewriting unchanged files to speed up repeated exports.
	same, err := filesHaveSameContent(src, dst)
	if err != nil {
		return fmt.Errorf("failed to compare files: %v", err)
	}
	if same {
		return nil
	}

	// Open the source file
	srcFile, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("failed to open source file: %v", err)
	}
	defer srcFile.Close()

	// Create the destination file
	dstFile, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return fmt.Errorf("failed to create destination file: %v", err)
	}
	defer dstFile.Close()

	// Copy the contents
	if _, err := io.Copy(dstFile, srcFile); err != nil {
		return fmt.Errorf("failed to copy file contents: %v", err)
	}

	return nil
}

func filesHaveSameContent(src, dst string) (bool, error) {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return false, err
	}
	dstInfo, err := os.Stat(dst)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}

	// Fast path: different size means definitely changed.
	if srcInfo.Size() != dstInfo.Size() {
		return false, nil
	}

	srcHash, err := hashFile(src)
	if err != nil {
		return false, err
	}
	dstHash, err := hashFile(dst)
	if err != nil {
		return false, err
	}
	return srcHash == dstHash, nil
}

func hashFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()

	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// FileNode represents a file or directory in the hierarchical app.yaml content tree.
type FileNode struct {
	Name         string     `yaml:"name"`
	Type         string     `yaml:"type"` // "file" or "directory"
	Path         string     `yaml:"path,omitempty"`
	OriginalName string     `yaml:"originalName"`
	Content      []FileNode `yaml:"content,omitempty"`
}

// AppFileEntry is a flat disk→original path mapping entry for easy resolving.
type AppFileEntry struct {
	Path         string `yaml:"path"`
	OriginalPath string `yaml:"originalPath"`
}

// AppStructure is written to app.yaml: hierarchical content plus a flat path map.
type AppStructure struct {
	Content []FileNode     `yaml:"content"`
	Files   []AppFileEntry `yaml:"files"`
}

// buildFileStructure recursively builds the hierarchical file structure for a directory.
func buildFileStructure(basePath string, currentPath string, pathMap map[string]string) (*FileNode, error) {
	fullPath := filepath.Join(basePath, currentPath)
	info, err := os.Stat(fullPath)
	if err != nil {
		return nil, fmt.Errorf("error reading path %s: %v", fullPath, err)
	}

	relPath := currentPath
	if relPath == "" {
		relPath = "."
	}
	relSlash := filepath.ToSlash(relPath)
	name := filepath.Base(fullPath)
	if relPath == "." {
		name = filepath.Base(basePath)
	}

	originalPath := resolveOriginalPath(relSlash, pathMap)
	originalName := name
	if relSlash != "." {
		originalName = filepath.Base(filepath.FromSlash(originalPath))
	}

	node := &FileNode{
		Name:         name,
		Path:         relSlash,
		OriginalName: originalName,
	}

	if info.IsDir() {
		node.Type = "directory"
		if relPath == "." {
			node.Path = ""
		}

		entries, err := os.ReadDir(fullPath)
		if err != nil {
			return nil, fmt.Errorf("error reading directory %s: %v", fullPath, err)
		}

		for _, entry := range entries {
			entryName := entry.Name()
			if entryName == "app.yaml" || strings.HasPrefix(entryName, ".") {
				continue
			}
			childRelPath := filepath.Join(currentPath, entryName)
			childNode, err := buildFileStructure(basePath, childRelPath, pathMap)
			if err != nil {
				log.Warnf("Error processing %s: %v", childRelPath, err)
				continue
			}
			node.Content = append(node.Content, *childNode)
		}
	} else {
		node.Type = "file"
	}

	return node, nil
}

// resolveOriginalPath returns the Mendix original path for a disk-relative path.
// For directories, derives the original prefix from a mapped child file.
func resolveOriginalPath(diskRel string, pathMap map[string]string) string {
	diskRel = filepath.ToSlash(diskRel)
	if diskRel == "" || diskRel == "." {
		return diskRel
	}
	if pathMap == nil {
		return diskRel
	}
	if mapped, ok := pathMap[diskRel]; ok && mapped != "" {
		return filepath.ToSlash(mapped)
	}
	return deriveOriginalDirPath(diskRel, pathMap)
}

// deriveOriginalDirPath derives a directory's original path from the mapped
// child files below it. Children whose original path has the same depth as
// their disk path map one-to-one onto the directory structure, so their prefix
// is authoritative; depth-changing mappings are only used as a fallback.
// Candidates are scanned in sorted order so the result never depends on Go's
// randomized map iteration order.
func deriveOriginalDirPath(diskRel string, pathMap map[string]string) string {
	prefix := diskRel + "/"
	dirDepth := len(strings.Split(diskRel, "/"))

	type childMapping struct {
		disk string
		orig string
	}
	children := make([]childMapping, 0, len(pathMap))
	for disk, orig := range pathMap {
		disk = filepath.ToSlash(disk)
		if strings.HasPrefix(disk, prefix) {
			children = append(children, childMapping{disk: disk, orig: filepath.ToSlash(orig)})
		}
	}
	sort.Slice(children, func(i, j int) bool {
		return children[i].disk < children[j].disk
	})

	fallback := ""
	for _, child := range children {
		origParts := strings.Split(child.orig, "/")
		if len(origParts) < dirDepth {
			continue
		}
		derived := strings.Join(origParts[:dirDepth], "/")
		if len(origParts) == len(strings.Split(child.disk, "/")) {
			return derived
		}
		if fallback == "" {
			fallback = derived
		}
	}
	if fallback != "" {
		return fallback
	}
	return diskRel
}

func buildFlatPathMap(outputDirectory string, pathMap map[string]string) ([]AppFileEntry, error) {
	files := make([]AppFileEntry, 0)
	err := filepath.WalkDir(outputDirectory, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := d.Name()
		if d.IsDir() {
			if path != outputDirectory && strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if name == "app.yaml" || strings.HasPrefix(name, ".") {
			return nil
		}

		relPath, err := filepath.Rel(outputDirectory, path)
		if err != nil {
			return err
		}
		relPath = filepath.ToSlash(relPath)
		files = append(files, AppFileEntry{
			Path:         relPath,
			OriginalPath: resolveOriginalPath(relPath, pathMap),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].Path < files[j].Path
	})
	return files, nil
}

// generateAppYaml writes hierarchical content (with originalName) plus a flat path mapping list.
// pathMap maps disk-relative file paths to Mendix original paths.
func generateAppYaml(outputDirectory string, pathMap map[string]string) error {
	log.Infof("Generating app.yaml with file structure and path map")

	rootNode, err := buildFileStructure(outputDirectory, "", pathMap)
	if err != nil {
		return fmt.Errorf("error building file structure: %v", err)
	}

	files, err := buildFlatPathMap(outputDirectory, pathMap)
	if err != nil {
		return fmt.Errorf("error building path map: %v", err)
	}

	appStructure := AppStructure{
		Content: rootNode.Content,
		Files:   files,
	}

	yamlData, err := yaml.Marshal(appStructure)
	if err != nil {
		return fmt.Errorf("error marshaling app structure to YAML: %v", err)
	}

	appYamlPath := filepath.Join(outputDirectory, "app.yaml")
	if err := os.WriteFile(appYamlPath, yamlData, 0644); err != nil {
		return fmt.Errorf("error writing app.yaml: %v", err)
	}

	log.Infof("Generated app.yaml at %s (%d content roots, %d mapped files)", appYamlPath, len(rootNode.Content), len(files))
	return nil
}

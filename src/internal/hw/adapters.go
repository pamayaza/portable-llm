package hw

import (
	"encoding/base64"
	"strings"
	"unicode/utf8"
)

// adapterNameEncoding turns the adapter name in $_ into base64 of its UTF-8
// bytes. PowerShell writes text in the console code page, which garbles accents
// (and the console page must not be changed), so the name travels as ASCII.
var adapterNameEncoding = base64Of("Name")

// base64Of is the PowerShell expression that encodes one property of $_ (an
// empty value gives an empty text).
func base64Of(property string) string {
	return "[Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes([string]$_." + property + "))"
}

// windowsAdapterQuery asks Windows for every display adapter. Each adapter is
// one line: its name, its maker and its device id (PNPDeviceID), each as base64
// of its UTF-8 bytes, separated by semicolons. The maker and the device id do
// not change with the language of Windows, so they tell the generic Windows
// driver from a real card. The memory it reports
// (Win32_VideoController.AdapterRAM) is a 32-bit number that is wrong for any
// card above 4 GiB, so it is not used.
var windowsAdapterQuery = "Get-CimInstance Win32_VideoController | ForEach-Object { (" +
	adapterNameEncoding + ") + ';' + (" + base64Of("AdapterCompatibility") + ") + ';' + (" + base64Of("PNPDeviceID") + ") }"

// virtualAdapterWords mark display adapters that are not real graphics cards
// (remote desktop, virtual machines, the generic Windows driver).
var virtualAdapterWords = []string{
	"basic display", "basic render", "remote display", "hyper-v", "virtual",
	"vmware", "virtualbox", "parsec", "indirect display", "displaylink",
	"básico", "basico", // the generic Windows driver on a Spanish system
}

// decodeAdapterField decodes one base64 field of the query output.
func decodeAdapterField(enc string) (string, bool) {
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil || !utf8.Valid(raw) {
		return "", false
	}
	return strings.TrimSpace(string(raw)), true
}

// parseAdapterNames reads one adapter per line: its name in base64 and, after
// semicolons, its maker and device id in base64 (both optional). It skips blank
// lines, lines that do not decode and adapters that are not real graphics
// cards.
func parseAdapterNames(out string) []string {
	var names []string
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Split(strings.TrimSpace(line), ";") // also removes a trailing \r
		if fields[0] == "" {
			continue
		}
		name, ok := decodeAdapterField(fields[0])
		if !ok {
			continue
		}
		var maker, deviceID string
		if len(fields) > 1 {
			maker, _ = decodeAdapterField(fields[1])
		}
		if len(fields) > 2 {
			deviceID, _ = decodeAdapterField(fields[2])
		}
		if name == "" || isVirtualAdapter(name) || isGenericDriver(maker, deviceID) {
			continue
		}
		names = append(names, name)
	}
	return names
}

// isGenericDriver tells the adapters that Windows itself provides (the basic
// display and render adapters, remote and virtual displays) from a real card by
// the device id and the maker, which are the same in every language of Windows.
func isGenericDriver(maker, deviceID string) bool {
	id := strings.ToUpper(deviceID)
	for _, prefix := range []string{`ROOT\`, `SWD\`, `VMBUS\`} {
		if strings.HasPrefix(id, prefix) {
			return true
		}
	}
	return strings.HasPrefix(strings.ToLower(maker), "microsoft")
}

func isVirtualAdapter(name string) bool {
	n := strings.ToLower(name)
	for _, w := range virtualAdapterWords {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}

// mergeAdapters adds the adapters in names that are not already in gpus. A card
// that nvidia-smi already listed keeps its measured memory; the others have
// unknown memory (VRAMBytes 0), which Choose treats as "could not be measured".
func mergeAdapters(gpus []GPU, names []string) []GPU {
	for _, name := range names {
		known := false
		for _, g := range gpus {
			if strings.EqualFold(g.Name, name) {
				known = true
				break
			}
		}
		if !known {
			gpus = append(gpus, GPU{Name: name, Vendor: vendorOf(name)})
		}
	}
	return gpus
}

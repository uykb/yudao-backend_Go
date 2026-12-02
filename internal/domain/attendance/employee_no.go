package attendance

import "strings"

// FactoryPrefix returns the canonical employee number prefix for a factory:
// "a" for 鳌头厂区 (AOTOU) and "x" for 新和厂区 (XINHE).
func FactoryPrefix(factoryName string) string {
	f := strings.TrimSpace(factoryName)
	upper := strings.ToUpper(f)
	if strings.Contains(f, "鳌头") || upper == "AOTOU" {
		return "a"
	}
	return "x"
}

// FormatFactoryEmployeeNo attaches the lowercase factory prefix ("a" or "x") to rawNo
// unless rawNo already carries that factory's lowercase prefix.
// Case-sensitive checks ensure existing uppercase codes like "A104" or "C031" become "xA104" / "aC031".
func FormatFactoryEmployeeNo(rawNo, factoryName string) string {
	no := strings.TrimSpace(rawNo)
	if no == "" {
		return ""
	}
	prefix := FactoryPrefix(factoryName)
	if strings.HasPrefix(no, prefix) {
		return no
	}
	return prefix + no
}

// StripFactoryPrefix removes a leading lowercase "a" or "x" factory prefix
// so raw Hikvision job numbers can be compared or pushed back to Hikvision Cloud.
func StripFactoryPrefix(empNo string) string {
	no := strings.TrimSpace(empNo)
	if len(no) > 1 && (no[0] == 'a' || no[0] == 'x') {
		return no[1:]
	}
	return no
}

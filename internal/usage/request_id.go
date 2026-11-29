package usage

// IsSafeRequestID defines the request ID format shared by the gateway header,
// ledger lookup, and student receipt route. Keep IDs path-safe and printable.
func IsSafeRequestID(value string) bool {
	if len(value) == 0 || len(value) > 128 || value == "." || value == ".." {
		return false
	}
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
			continue
		}
		switch ch {
		case '-', '_', '.', ':', '~':
		default:
			return false
		}
	}
	return true
}

// SingleSafeRequestID rejects repeated headers as ambiguous and returns only
// an ID that IsSafeRequestID can also resolve as a single student receipt path.
func SingleSafeRequestID(values []string) string {
	if len(values) != 1 || !IsSafeRequestID(values[0]) {
		return ""
	}
	return values[0]
}

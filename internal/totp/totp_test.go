package totp

import (
	"bytes"
	"crypto/sha1"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"image/png"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestGenerateSecret(t *testing.T) {
	seen := make(map[string]struct{}, 64)
	validB32 := regexp.MustCompile(`^[A-Z2-7]{32}$`)

	for i := 0; i < 64; i++ {
		sec, err := GenerateSecret()
		if err != nil {
			t.Fatalf("GenerateSecret() error: %v", err)
		}
		if !validB32.MatchString(sec) {
			t.Fatalf("secret %q does not match 32-char unpadded Base32", sec)
		}
		raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(sec)
		if err != nil {
			t.Fatalf("decode secret %q: %v", sec, err)
		}
		if len(raw) != DefaultSecretBytes {
			t.Fatalf("decoded secret length = %d, want %d", len(raw), DefaultSecretBytes)
		}
		if _, dup := seen[sec]; dup {
			t.Fatalf("duplicate secret generated: %q", sec)
		}
		seen[sec] = struct{}{}
	}
}

func TestProvisioningURI(t *testing.T) {
	uri := ProvisioningURI("Tersewire", "ada@tersewire.local", "jbsw y3dp-ehpk3pxp==")
	want := "otpauth://totp/Tersewire:ada@tersewire.local?secret=JBSWY3DPEHPK3PXP&issuer=Tersewire&algorithm=SHA1&digits=6&period=30"
	if uri != want {
		t.Fatalf("ProvisioningURI() =\n  %q\nwant:\n  %q", uri, want)
	}

	uriSpaces := ProvisioningURI("Tersewire Social", "grace hopper", "JBSWY3DPEHPK3PXP")
	wantSpaces := "otpauth://totp/Tersewire%20Social:grace%20hopper?secret=JBSWY3DPEHPK3PXP&issuer=Tersewire%20Social&algorithm=SHA1&digits=6&period=30"
	if uriSpaces != wantSpaces {
		t.Fatalf("ProvisioningURI(spaces) =\n  %q\nwant:\n  %q", uriSpaces, wantSpaces)
	}
}

func TestRFC6238TestVectors(t *testing.T) {
	// Official RFC 6238 Appendix B SHA-1 test seed: ASCII "12345678901234567890".
	seedBytes := []byte("12345678901234567890")
	secret := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(seedBytes)

	vectors := []struct {
		unixSec int64
		want8   string
		want6   string
	}{
		{59, "94287082", "287082"},
		{1111111109, "07081804", "081804"},
		{1111111111, "14050471", "050471"},
		{1234567890, "89005924", "005924"},
		{2000000000, "69279037", "279037"},
		{20000000000, "65353130", "353130"},
	}

	for _, vec := range vectors {
		counter := uint64(vec.unixSec / DefaultPeriodSeconds)
		got8 := generateHOTP(seedBytes, counter, 8, sha1.New)
		if got8 != vec.want8 {
			t.Errorf("RFC6238 8-digit at t=%d: got %q, want %q", vec.unixSec, got8, vec.want8)
		}

		got6, err := GenerateCode(secret, time.Unix(vec.unixSec, 0).UTC())
		if err != nil {
			t.Fatalf("GenerateCode(t=%d) error: %v", vec.unixSec, err)
		}
		if got6 != vec.want6 {
			t.Errorf("GenerateCode(t=%d) = %q, want %q", vec.unixSec, got6, vec.want6)
		}
	}

	// Invalid secret and negative timestamp rejections.
	if _, err := GenerateCode("!!!not-base32!!!", time.Unix(1234567890, 0)); !errors.Is(err, ErrInvalidSecret) {
		t.Fatalf("invalid secret err = %v, want ErrInvalidSecret", err)
	}
	if _, err := GenerateCode("", time.Unix(1234567890, 0)); !errors.Is(err, ErrInvalidSecret) {
		t.Fatalf("empty secret err = %v, want ErrInvalidSecret", err)
	}
	if _, err := GenerateCode(secret, time.Unix(-10, 0)); !errors.Is(err, ErrInvalidTime) {
		t.Fatalf("negative time err = %v, want ErrInvalidTime", err)
	}
}

func TestVerifyCodeClockSkewAndFormatting(t *testing.T) {
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatalf("GenerateSecret: %v", err)
	}

	now := time.Unix(1735000000, 0).UTC()
	codeNow, err := GenerateCode(secret, now)
	if err != nil {
		t.Fatalf("GenerateCode(now): %v", err)
	}
	codePrev, _ := GenerateCode(secret, now.Add(-30*time.Second))
	codeNext, _ := GenerateCode(secret, now.Add(30*time.Second))
	codeTooOld, _ := GenerateCode(secret, now.Add(-60*time.Second))
	codeTooNew, _ := GenerateCode(secret, now.Add(60*time.Second))

	// Exact step and ±1 step clock skew must pass.
	if !VerifyCode(secret, codeNow, now) {
		t.Fatal("exact step code failed verification")
	}
	if !VerifyCode(secret, codePrev, now) {
		t.Fatal("-1 step skew code failed verification")
	}
	if !VerifyCode(secret, codeNext, now) {
		t.Fatal("+1 step skew code failed verification")
	}

	// Formatting with spaces and hyphens must be stripped cleanly.
	formatted := " " + codeNow[:3] + "-" + codeNow[3:] + " "
	if !VerifyCode(secret, formatted, now) {
		t.Fatalf("formatted code %q failed verification", formatted)
	}
	spaced := codeNow[:2] + " " + codeNow[2:4] + " " + codeNow[4:]
	if !VerifyCode(secret, spaced, now) {
		t.Fatalf("spaced code %q failed verification", spaced)
	}

	// ±2 steps must be rejected (unless an extreme 1-in-10^6 collision occurred).
	if codeTooOld != codePrev && codeTooOld != codeNow && codeTooOld != codeNext {
		if VerifyCode(secret, codeTooOld, now) {
			t.Fatal("-2 step code should have been rejected")
		}
	}
	if codeTooNew != codePrev && codeTooNew != codeNow && codeTooNew != codeNext {
		if VerifyCode(secret, codeTooNew, now) {
			t.Fatal("+2 step code should have been rejected")
		}
	}

	// Invalid inputs must fail closed.
	invalidCodes := []string{"", "12345", "1234567", "abcdef", "12345a", "------"}
	for _, bad := range invalidCodes {
		if VerifyCode(secret, bad, now) {
			t.Errorf("invalid code %q should have been rejected", bad)
		}
	}
	if VerifyCode("not-valid-b32!", codeNow, now) {
		t.Fatal("invalid secret should fail verification")
	}
	if VerifyCode(secret, codeNow, time.Unix(-1, 0)) {
		t.Fatal("negative timestamp should fail verification")
	}

	// Epoch boundary (counter == 0) must not underflow when checking delta = -1.
	epochTime := time.Unix(5, 0).UTC()
	epochCode, err := GenerateCode(secret, epochTime)
	if err != nil {
		t.Fatalf("GenerateCode(epoch): %v", err)
	}
	if !VerifyCode(secret, epochCode, epochTime) {
		t.Fatal("epoch boundary code failed verification")
	}
}

func TestRecoveryCodesGenerationAndConsumption(t *testing.T) {
	plain, hashes, err := GenerateRecoveryCodes(0)
	if err != nil {
		t.Fatalf("GenerateRecoveryCodes(0) error: %v", err)
	}
	if len(plain) != DefaultRecoveryCount || len(hashes) != DefaultRecoveryCount {
		t.Fatalf("got %d plain / %d hashes, want %d", len(plain), len(hashes), DefaultRecoveryCount)
	}

	codePattern := regexp.MustCompile(`^[2-9A-HJ-NP-Z]{4}-[2-9A-HJ-NP-Z]{4}$`)
	hashPattern := regexp.MustCompile(`^[0-9a-f]{64}$`)
	seen := make(map[string]struct{}, len(plain))
	for i, c := range plain {
		if !codePattern.MatchString(c) {
			t.Errorf("recovery code[%d] = %q does not match XXXX-XXXX format", i, c)
		}
		if !hashPattern.MatchString(hashes[i]) {
			t.Errorf("recovery hash[%d] = %q is not 64-char lowercase sha256 hex", i, hashes[i])
		}
		if _, dup := seen[c]; dup {
			t.Errorf("duplicate recovery code %q", c)
		}
		seen[c] = struct{}{}
	}

	// Keep snapshot of original hashes to ensure ConsumeRecoveryCode never mutates input.
	origCopy := append([]string(nil), hashes...)

	// Consume with lowercase + spaces instead of hyphen.
	cand := "  " + strings.ToLower(strings.ReplaceAll(plain[3], "-", " ")) + "  "
	remaining, matched := ConsumeRecoveryCode(hashes, cand)
	if !matched {
		t.Fatalf("expected recovery code %q to match", plain[3])
	}
	if len(remaining) != len(hashes)-1 {
		t.Fatalf("remaining length = %d, want %d", len(remaining), len(hashes)-1)
	}
	for i := range origCopy {
		if hashes[i] != origCopy[i] {
			t.Fatal("ConsumeRecoveryCode mutated input slice")
		}
	}

	// Replay of consumed code MUST fail.
	remaining2, matched2 := ConsumeRecoveryCode(remaining, plain[3])
	if matched2 || len(remaining2) != len(remaining) {
		t.Fatal("replaying consumed recovery code must fail")
	}

	// Invalid / empty candidates must fail.
	if _, ok := ConsumeRecoveryCode(remaining, "ZZZZ-ZZZZ"); ok {
		t.Fatal("bogus recovery code should fail")
	}
	if _, ok := ConsumeRecoveryCode(remaining, "   ---   "); ok {
		t.Fatal("empty recovery code should fail")
	}

	// Consume all remaining codes cleanly.
	cur := remaining
	for i, c := range plain {
		if i == 3 {
			continue
		}
		var ok bool
		cur, ok = ConsumeRecoveryCode(cur, strings.ReplaceAll(c, "-", ""))
		if !ok {
			t.Fatalf("expected remaining code[%d] %q to match", i, c)
		}
	}
	if len(cur) != 0 {
		t.Fatalf("expected 0 remaining codes, got %d", len(cur))
	}
}

func TestOfflineQRCodeGeneration(t *testing.T) {
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatalf("GenerateSecret: %v", err)
	}
	uri := ProvisioningURI("Tersewire", "ada@tersewire.local", secret)

	// 1. Raw PNG generation + decode validation.
	pngBytes, err := QRCodePNG(uri, 256)
	if err != nil {
		t.Fatalf("QRCodePNG error: %v", err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatalf("png.DecodeConfig failed: %v", err)
	}
	if cfg.Width != 256 || cfg.Height != 256 {
		t.Fatalf("PNG dimensions = %dx%d, want 256x256", cfg.Width, cfg.Height)
	}

	// 2. PNG data URI generation.
	dataURI, err := QRCodeDataURI(uri, 0)
	if err != nil {
		t.Fatalf("QRCodeDataURI error: %v", err)
	}
	const pngPrefix = "data:image/png;base64,"
	if !strings.HasPrefix(dataURI, pngPrefix) {
		t.Fatalf("QRCodeDataURI missing prefix %q", pngPrefix)
	}
	decodedPNG, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(dataURI, pngPrefix))
	if err != nil {
		t.Fatalf("base64 decode PNG data URI: %v", err)
	}
	if _, err := png.DecodeConfig(bytes.NewReader(decodedPNG)); err != nil {
		t.Fatalf("decoded PNG data URI invalid: %v", err)
	}

	// 3. Inline SVG generation.
	svg, err := QRCodeSVG(uri, 200)
	if err != nil {
		t.Fatalf("QRCodeSVG error: %v", err)
	}
	for _, wantSubstr := range []string{
		`<svg xmlns="http://www.w3.org/2000/svg"`,
		`width="200" height="200"`,
		`<rect width="100%" height="100%" fill="#ffffff"/>`,
		`<path fill="#000000" d="M`,
		`</svg>`,
	} {
		if !strings.Contains(svg, wantSubstr) {
			t.Errorf("QRCodeSVG missing expected fragment %q", wantSubstr)
		}
	}

	// 4. SVG data URI generation.
	svgURI, err := QRCodeSVGDataURI(uri, 200)
	if err != nil {
		t.Fatalf("QRCodeSVGDataURI error: %v", err)
	}
	const svgPrefix = "data:image/svg+xml;base64,"
	if !strings.HasPrefix(svgURI, svgPrefix) {
		t.Fatalf("QRCodeSVGDataURI missing prefix %q", svgPrefix)
	}
	decodedSVG, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(svgURI, svgPrefix))
	if err != nil || string(decodedSVG) != svg {
		t.Fatalf("decoded SVG data URI mismatch: err=%v", err)
	}

	// 5. Empty content rejected cleanly.
	if _, err := QRCodePNG("   ", 256); !errors.Is(err, ErrEmptyQRContent) {
		t.Fatalf("QRCodePNG empty err = %v, want ErrEmptyQRContent", err)
	}
	if _, err := QRCodeDataURI("", 256); !errors.Is(err, ErrEmptyQRContent) {
		t.Fatalf("QRCodeDataURI empty err = %v, want ErrEmptyQRContent", err)
	}
	if _, err := QRCodeSVG("", 256); !errors.Is(err, ErrEmptyQRContent) {
		t.Fatalf("QRCodeSVG empty err = %v, want ErrEmptyQRContent", err)
	}
}

func TestVerifyCodeStep(t *testing.T) {
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatalf("GenerateSecret: %v", err)
	}

	now := time.Unix(1_700_000_010, 0).UTC()
	baseStep := now.Unix() / DefaultPeriodSeconds

	codePrev, err := GenerateCode(secret, now.Add(-30*time.Second))
	if err != nil {
		t.Fatalf("GenerateCode -30s: %v", err)
	}
	codeCurr, err := GenerateCode(secret, now)
	if err != nil {
		t.Fatalf("GenerateCode now: %v", err)
	}
	codeNext, err := GenerateCode(secret, now.Add(30*time.Second))
	if err != nil {
		t.Fatalf("GenerateCode +30s: %v", err)
	}
	codeTooOld, err := GenerateCode(secret, now.Add(-60*time.Second))
	if err != nil {
		t.Fatalf("GenerateCode -60s: %v", err)
	}

	if step, ok := VerifyCodeStep(secret, codePrev, now); !ok || step != baseStep-1 {
		t.Fatalf("VerifyCodeStep(prev) = (%d, %v), want (%d, true)", step, ok, baseStep-1)
	}
	if step, ok := VerifyCodeStep(secret, codeCurr, now); !ok || step != baseStep {
		t.Fatalf("VerifyCodeStep(curr) = (%d, %v), want (%d, true)", step, ok, baseStep)
	}
	if step, ok := VerifyCodeStep(secret, codeNext, now); !ok || step != baseStep+1 {
		t.Fatalf("VerifyCodeStep(next) = (%d, %v), want (%d, true)", step, ok, baseStep+1)
	}
	if codeTooOld != codePrev && codeTooOld != codeCurr && codeTooOld != codeNext {
		if step, ok := VerifyCodeStep(secret, codeTooOld, now); ok || step != 0 {
			t.Fatalf("VerifyCodeStep(-60s) = (%d, %v), want (0, false)", step, ok)
		}
	}
	if step, ok := VerifyCodeStep(secret, "abcdef", now); ok || step != 0 {
		t.Fatalf("VerifyCodeStep(non-digit) = (%d, %v), want (0, false)", step, ok)
	}
	if step, ok := VerifyCodeStep(secret, codeCurr, time.Unix(-1, 0)); ok || step != 0 {
		t.Fatalf("VerifyCodeStep(negative time) = (%d, %v), want (0, false)", step, ok)
	}
	if !VerifyCode(secret, codeCurr, now) {
		t.Fatalf("VerifyCode should delegate to VerifyCodeStep and return true")
	}
}

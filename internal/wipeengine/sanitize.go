package wipeengine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"cleanslate/internal/discovery"
)

const (
	sanitizeScopeSuccess = "Windows IOCTL_STORAGE_REINITIALIZE_MEDIA completed without error; firmware executed device-native sanitize. Microsoft notes IOCTL_STORAGE_REINITIALIZE_MEDIA does not guarantee data unrecoverability across all areas of the media."
	sanitizeScopeFailure = "Windows IOCTL_STORAGE_REINITIALIZE_MEDIA did not complete successfully; Microsoft does not guarantee data unrecoverability across all areas of the media."
)

// RunNativeSanitize invokes Windows IOCTL_STORAGE_REINITIALIZE_MEDIA for a positively
// identified SSD or NVMe drive with NativeSanitizeSupported == true. It NEVER falls
// back to overwrite on error, rejection, or unsupported responses.
func RunNativeSanitize(
	ctx context.Context,
	drive discovery.DriveInfo,
	disk RawDisk,
	onProgress func(WipeProgress),
) WipeResult {
	if ctx == nil {
		ctx = context.Background()
	}
	startedAt := time.Now()

	if err := validateNativeSanitizeDrive(drive, disk); err != nil {
		return WipeResult{
			Method:            MethodNativeSanitize,
			Outcome:           OutcomeFailed,
			Headline:          "Device-native sanitize rejected",
			Summary:           err.Error(),
			StartedAt:         startedAt,
			EndedAt:           time.Now(),
			ErrMessage:        err.Error(),
			VerificationScope: sanitizeScopeFailure,
		}
	}

	if err := ctx.Err(); err != nil {
		return WipeResult{
			Method:            MethodNativeSanitize,
			Outcome:           OutcomeInconclusive,
			Headline:          "Device-native sanitize cancelled before execution",
			Summary:           err.Error(),
			StartedAt:         startedAt,
			EndedAt:           time.Now(),
			ErrMessage:        err.Error(),
			VerificationScope: sanitizeScopeFailure,
		}
	}

	totalBytes := drive.Identity.CapacityBytes
	if totalBytes == 0 {
		totalBytes = disk.SizeBytes()
	}
	methodLabel := sanitizeMethodLabel(drive.NativeSanitizeMethod)
	sanitizeDetail := buildSanitizeDetail(drive.NativeSanitizeMethod)

	pass := PassStatus{
		Index:   1,
		Name:    "Device-native sanitize",
		Pattern: methodLabel,
		State:   "running",
	}

	emitSanitizeProgress := func(pct float64, elapsed time.Duration, state string, statusText string) {
		if onProgress == nil {
			return
		}
		p := pass
		p.State = state
		p.Duration = elapsed
		onProgress(WipeProgress{
			Method:         MethodNativeSanitize,
			CurrentPass:    1,
			TotalPasses:    1,
			OverallPercent: pct,
			PassPercent:    pct,
			Passes:         []PassStatus{p},
			Elapsed:        elapsed,
			TotalBytes:     totalBytes,
			CancelAllowed:  false,
			StatusText:     statusText,
		})
	}

	// Firmware sanitize cannot be safely cancelled once IOCTL is submitted.
	emitSanitizeProgress(0, 0, "running", fmt.Sprintf("Submitting %s...", sanitizeDetail))

	ioctlErr := disk.ReinitializeMedia(drive.NativeSanitizeMethod, DefaultSanitizeTimeoutSeconds, false)
	endedAt := time.Now()
	elapsed := nonNegativeDuration(endedAt.Sub(startedAt))
	pass.Duration = elapsed

	if ioctlErr == nil {
		pass.State = "completed"
		emitSanitizeProgress(100, elapsed, "completed", "Device-native sanitize completed")
		return WipeResult{
			Method:            MethodNativeSanitize,
			Outcome:           OutcomeCompleted,
			Headline:          "Device-native sanitize completed",
			Summary:           fmt.Sprintf("Windows %s succeeded for %s.", sanitizeDetail, drive.Identity.Model),
			StartedAt:         startedAt,
			EndedAt:           endedAt,
			Passes:            []PassStatus{pass},
			SanitizeDetail:    sanitizeDetail,
			ProgressPercent:   100,
			VerificationScope: sanitizeScopeSuccess,
		}
	}

	if isDisconnectError(ioctlErr) {
		pass.State = "inconclusive"
		emitSanitizeProgress(0, elapsed, "inconclusive", "Device disconnected during firmware sanitize")
		return WipeResult{
			Method:            MethodNativeSanitize,
			Outcome:           OutcomeInconclusive,
			Headline:          "Drive disconnected during device-native sanitize",
			Summary:           fmt.Sprintf("%s interrupted by disconnect: %v", sanitizeDetail, ioctlErr),
			StartedAt:         startedAt,
			EndedAt:           endedAt,
			Passes:            []PassStatus{pass},
			SanitizeDetail:    sanitizeDetail,
			ErrMessage:        ioctlErr.Error(),
			VerificationScope: sanitizeScopeFailure,
		}
	}

	pass.State = "failed"
	emitSanitizeProgress(0, elapsed, "failed", "Device-native sanitize failed")
	return WipeResult{
		Method:            MethodNativeSanitize,
		Outcome:           OutcomeFailed,
		Headline:          "Device-native sanitize failed (no overwrite fallback)",
		Summary:           fmt.Sprintf("%s failed: %v. Overwrite fallback is prohibited for SSD/NVMe media.", sanitizeDetail, ioctlErr),
		StartedAt:         startedAt,
		EndedAt:           endedAt,
		Passes:            []PassStatus{pass},
		SanitizeDetail:    sanitizeDetail,
		ErrMessage:        ioctlErr.Error(),
		VerificationScope: sanitizeScopeFailure,
	}
}

func validateNativeSanitizeDrive(drive discovery.DriveInfo, disk RawDisk) error {
	if disk == nil {
		return errors.New("raw disk handle must not be nil")
	}
	if drive.Identity.Media != discovery.MediaNVMe && drive.Identity.Media != discovery.MediaSSD {
		return fmt.Errorf("device-native sanitize is only permitted for SSD or NVMe media (got %q)", drive.Identity.Media)
	}
	if !drive.NativeSanitizeSupported {
		return errors.New("drive does not report supported device-native sanitize capability")
	}
	if drive.Eligibility != "" && drive.Eligibility != discovery.EligibleNativeSanitize {
		return fmt.Errorf("drive eligibility %q does not permit device-native sanitize", drive.Eligibility)
	}

	switch drive.Identity.Media {
	case discovery.MediaNVMe:
		switch drive.NativeSanitizeMethod {
		case discovery.SanitizeBlockErase, discovery.SanitizeCryptoErase, discovery.SanitizeDefault:
		default:
			return fmt.Errorf("invalid NVMe native sanitize method %q", drive.NativeSanitizeMethod)
		}
	case discovery.MediaSSD:
		if drive.NativeSanitizeMethod != discovery.SanitizeSATADefault {
			return fmt.Errorf("invalid SATA SSD native sanitize method %q", drive.NativeSanitizeMethod)
		}
	}
	return nil
}

func sanitizeMethodLabel(method discovery.SanitizeMethod) string {
	switch method {
	case discovery.SanitizeBlockErase:
		return "NVMe Block Erase"
	case discovery.SanitizeCryptoErase:
		return "NVMe Crypto Erase"
	case discovery.SanitizeDefault:
		return "NVMe Default Sanitize"
	case discovery.SanitizeSATADefault:
		return "SATA Sanitize (NULL input buffer)"
	default:
		return string(method)
	}
}

func buildSanitizeDetail(method discovery.SanitizeMethod) string {
	if method == discovery.SanitizeSATADefault {
		return "IOCTL_STORAGE_REINITIALIZE_MEDIA (SATA SSD, NULL input buffer)"
	}
	return fmt.Sprintf(
		"IOCTL_STORAGE_REINITIALIZE_MEDIA (%s, TimeoutInSeconds=%d, DisallowUnrestrictedSanitizeExit=false)",
		sanitizeMethodLabel(method),
		DefaultSanitizeTimeoutSeconds,
	)
}

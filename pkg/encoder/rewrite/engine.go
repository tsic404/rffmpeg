package rewrite

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tsic404/rffmpeg/pkg/encoder"
	"github.com/tsic404/rffmpeg/pkg/ffmpegopts"
)

// EngineCoordinator implements the RewriteEngine interface.
// It orchestrates all rewrite components (classifier, translator, injector, auditor, notifier)
// to perform complete encoder parameter rewriting.
type EngineCoordinator struct {
	// classifier determines the rewrite scenario
	classifier ScenarioClassifier

	// translator handles parameter translation between encoders
	translator ParameterTranslator

	// hardwareInjector injects hardware-specific parameters
	hardwareInjector HardwareInjector

	// auditRecorder records audit information
	auditRecorder AuditRecorder

	// notifier outputs real-time notifications
	notifier Notifier

	// config holds engine configuration
	config *EngineConfig
}

// EngineConfig holds configuration for the engine coordinator.
type EngineConfig struct {
	// EnableAudit enables audit recording
	EnableAudit bool

	// EnableNotifications enables stderr notifications
	EnableNotifications bool

	// SilentMode disables all notifications
	SilentMode bool

	// DefaultCodec is the default codec when none is specified
	DefaultCodec encoder.CodecFormat
}

// DefaultEngineConfig returns the default engine configuration.
func DefaultEngineConfig() *EngineConfig {
	return &EngineConfig{
		EnableAudit:         true,
		EnableNotifications: true,
		SilentMode:          false,
		DefaultCodec:        encoder.CodecH264,
	}
}

// NewEngineCoordinator creates a new engine coordinator with default components.
func NewEngineCoordinator() *EngineCoordinator {
	return &EngineCoordinator{
		classifier:       NewScenarioClassifier(),
		translator:       NewTranslatorAdapter(),
		hardwareInjector: NewHardwareInjector(),
		config:           DefaultEngineConfig(),
	}
}

// NewEngineCoordinatorWithComponents creates a new engine coordinator with custom components.
func NewEngineCoordinatorWithComponents(
	classifier ScenarioClassifier,
	translator ParameterTranslator,
	injector HardwareInjector,
	recorder AuditRecorder,
	notifier Notifier,
	config *EngineConfig,
) *EngineCoordinator {
	e := &EngineCoordinator{
		classifier:       classifier,
		translator:       translator,
		hardwareInjector: injector,
		auditRecorder:    recorder,
		notifier:         notifier,
	}
	if config != nil {
		e.config = config
	} else {
		e.config = DefaultEngineConfig()
	}
	return e
}

// SetClassifier sets the scenario classifier implementation.
func (e *EngineCoordinator) SetClassifier(classifier ScenarioClassifier) {
	e.classifier = classifier
}

// SetTranslator sets the parameter translator implementation.
func (e *EngineCoordinator) SetTranslator(translator ParameterTranslator) {
	e.translator = translator
}

// SetHardwareInjector sets the hardware injector implementation.
func (e *EngineCoordinator) SetHardwareInjector(injector HardwareInjector) {
	e.hardwareInjector = injector
}

// SetAuditRecorder sets the audit recorder implementation.
func (e *EngineCoordinator) SetAuditRecorder(recorder AuditRecorder) {
	e.auditRecorder = recorder
}

// SetNotifier sets the notifier implementation.
func (e *EngineCoordinator) SetNotifier(notifier Notifier) {
	e.notifier = notifier
}

// Rewrite performs a complete rewrite of the encoder parameters: classify the
// scenario, select the target encoder, translate parameters, inject hardware
// parameters, record audit information, generate notifications, and return the
// rewritten parameters.
func (e *EngineCoordinator) Rewrite(ctx context.Context, req *EncoderRewriteRequest) (*EncoderRewriteResponse, error) {
	startTime := time.Now()

	// Generate request ID if not provided
	if req.RequestID == "" {
		req.RequestID = uuid.New().String()
	}
	if req.Timestamp.IsZero() {
		req.Timestamp = startTime
	}

	response := &EncoderRewriteResponse{
		RequestID:     req.RequestID,
		Timestamp:     startTime,
		AuditRecords:  make([]AuditRecord, 0),
		Notifications: make([]Notification, 0),
		Errors:        make([]RewriteError, 0),
		Warnings:      make([]string, 0),
	}

	// No video output: leave the user's arguments untouched. Injecting a video
	// encoder (-c:v) or video parameters would conflict with -vn and break
	// audio extraction and other non-video jobs. Inline "=" encoder options are
	// invalid ffmpeg syntax: they are not a selection and must not trigger
	// auto-selection, so the command is left for ffmpeg to reject.
	if HasNoVideoOutput(req.OriginalArgs) || HasInlineVideoEncoderSyntax(req.OriginalArgs) {
		response.RewrittenArgs = req.OriginalArgs
		return response, nil
	}

	// A request that names no encoder takes its target family from the output
	// container: the codec native ffmpeg would select for the effective output
	// format (C-72). A container without a video codec, a format ffmpeg cannot
	// determine, a family this engine does not model, or a family with no
	// usable encoder on this worker leaves the command to ffmpeg (C-69, C-72),
	// so no target is selected and nothing is injected.
	containerFormat := ""
	if req.SpecifiedEncoder == "" {
		var codec encoder.CodecFormat
		var ok bool
		containerFormat, codec, ok = containerTargetCodec(req.OriginalArgs, &req.HardwareCapabilities)
		if !ok {
			response.RewrittenArgs = req.OriginalArgs
			return response, nil
		}
		req.TargetCodec = codec
	}

	// Step 1: Classify the scenario
	scenario, err := e.classifier.Classify(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("classification failed: %w", err)
	}
	response.Scenario = scenario

	// Record scenario classification audit
	e.recordAudit(&response.AuditRecords, AuditRecord{
		ID:        uuid.New().String(),
		Timestamp: time.Now(),
		Operation: AuditOpScenarioClassify,
		Reason:    fmt.Sprintf("Classified as scenario: %s", scenario.String()),
		Success:   true,
	})

	// Get scenario info
	scenarioInfo := e.classifier.GetScenarioInfo(scenario)

	// Check for error scenarios
	if scenarioInfo.IsError {
		// Determine the correct error code based on scenario type
		errorCode := ErrFormatNotMatch
		if scenario == ScenarioEncoderUnsupported {
			errorCode = ErrEncoderUnsupported
		}
		response.Errors = append(response.Errors, RewriteError{
			Code:    errorCode,
			Message: scenarioInfo.Description,
		})
		// Generate a consistent rewrite notification even in error scenarios,
		// so the "[rffmpeg]" line is always visible to users.
		e.notify(response, NotificationLevelError, fmt.Sprintf(
			"[rffmpeg] %s -> (unavailable) (%s)",
			e.formatEncoder(req.SpecifiedEncoder),
			scenarioInfo.Description,
		))
		return response, nil
	}

	// Step 2: Select target encoder
	targetEncoder := e.classifier.SelectTargetEncoder(scenario, req)
	// The container-derived target must be runnable here; otherwise the
	// command is left to ffmpeg instead of failing as "no suitable encoder"
	// (C-72: no rewrite when the family's software encoder is unavailable).
	if req.SpecifiedEncoder == "" && (targetEncoder == "" || !req.HardwareCapabilities.HasEncoder(targetEncoder)) {
		response.RewrittenArgs = req.OriginalArgs
		return response, nil
	}
	if targetEncoder == "" {
		response.Errors = append(response.Errors, RewriteError{
			Code:    ErrNoSuitableEncoder,
			Message: "No suitable encoder found",
		})
		// Generate a consistent rewrite notification even when no target
		// encoder is found, so the "[rffmpeg]" line is not skipped
		// due to codec lookup failure.
		e.notify(response, NotificationLevelError, fmt.Sprintf(
			"[rffmpeg] %s -> (none) (No suitable encoder found)",
			e.formatEncoder(req.SpecifiedEncoder),
		))
		return response, nil
	}

	// Record encoder selection
	e.recordAudit(&response.AuditRecords, AuditRecord{
		ID:            uuid.New().String(),
		Timestamp:     time.Now(),
		Operation:     AuditOpEncoderSelect,
		SourceEncoder: req.SpecifiedEncoder,
		TargetEncoder: targetEncoder,
		Reason:        fmt.Sprintf("Selected encoder for scenario: %s", scenario.String()),
		Success:       true,
	})

	response.OriginalEncoder = req.SpecifiedEncoder
	response.TargetEncoder = targetEncoder
	response.ContainerFormat = containerFormat

	// Step 3: Translate parameters (if needed)
	var translatedParams map[string]string
	var paramsToFilter map[string]string    // Original params that should be filtered from args
	var sameNameConverted map[string]string // Same-name params whose values were converted
	var paramFateReport string              // User-visible summary of what happened to the user's params

	// When the user specified no encoder (auto-HW selection), the source for
	// translation is empty. User-supplied params like "-preset ultrafast" are
	// x264-style naming, so they must be translated from the codec's software
	// baseline (libx264 for H.264, etc.) to the chosen hardware encoder —
	// otherwise an incompatible value (e.g. ultrafast on h264_qsv) reaches
	// ffmpeg verbatim and fails with "Invalid argument".
	translationSource := req.SpecifiedEncoder
	if translationSource == "" {
		translationSource = SoftwareEncoderForCodec(targetEncoder.CodecFormat())
	}
	if scenarioInfo.RequiresTranslation && e.translator != nil && translationSource != "" {
		translationResult, err := e.translator.Translate(
			ctx,
			translationSource,
			targetEncoder,
			req.EncoderParams,
		)
		if err != nil {
			response.Warnings = append(response.Warnings, fmt.Sprintf("Translation warning: %v", err))
		}
		if translationResult != nil {
			translatedParams = translationResult.TranslatedParams
			if translatedParams == nil {
				translatedParams = make(map[string]string)
			}
			response.TranslationPerformed = true

			// Record translation audit
			e.recordAudit(&response.AuditRecords, AuditRecord{
				ID:            uuid.New().String(),
				Timestamp:     time.Now(),
				Operation:     AuditOpParamTranslate,
				SourceEncoder: req.SpecifiedEncoder,
				TargetEncoder: targetEncoder,
				Reason:        fmt.Sprintf("Translated %d parameters", len(translatedParams)),
				Success:       true,
			})

			// Merge hardware params from translator
			for k, v := range translationResult.HardwareParams {
				translatedParams[k] = v
			}

			// When translation is performed, filter out the original params
			// that were successfully translated (e.g., "crf" -> "quality").
			// ONLY records with Success=true are eligible: a FAILED record
			// may still carry a non-empty TargetParam, and filtering it
			// would silently drop the user's parameter (the translated value
			// is absent from TranslatedParams). Failed/Skipped params are
			// preserved by the translator itself.
			paramsToFilter = make(map[string]string)
			for _, record := range translationResult.AuditRecords {
				if record.Success &&
					record.SourceParam != "" && record.SourceParam != record.TargetParam && record.TargetParam != "" {
					paramsToFilter[record.SourceParam] = record.SourceValue
				}
			}

			// Same-name params whose VALUE was converted by a translation rule
			// (e.g., x264 preset "fast" -> NVENC "p5", audit Reason carries the
			// converter). These keep their flag name and get their value
			// rewritten in place. Hardware injections are not user params.
			sameNameConverted = make(map[string]string)
			for _, record := range translationResult.AuditRecords {
				if record.Success &&
					record.SourceParam != "" && record.SourceParam == record.TargetParam &&
					record.Reason != "" && record.Reason != encoder.ConverterUsedHardwareInjection {
					sameNameConverted[record.SourceParam] = record.TargetValue
				}
			}

			// Describe what became of the user's encoder parameters: without
			// this line an auto-hw upgrade silently remaps a quality setting
			// (crf -> global_quality) or leaves one the target encoder does
			// not support (tune on h264_qsv), and the user cannot tell.
			paramFateReport = formatParamFateReport(translationResult.AuditRecords, translatedParams, targetEncoder)
		} else {
			// Translation returned nil result, use original params
			translatedParams = make(map[string]string)
			for k, v := range req.EncoderParams {
				translatedParams[k] = v
			}
		}
	} else {
		// No translation needed, use original params
		translatedParams = make(map[string]string)
		for k, v := range req.EncoderParams {
			translatedParams[k] = v
		}
	}

	// Step 4: Inject hardware parameters (if needed)
	if scenarioInfo.RequiresHWInjection && e.hardwareInjector != nil {
		injectionResult, err := e.hardwareInjector.Inject(ctx, targetEncoder, translatedParams, &req.HardwareCapabilities)
		if err != nil {
			response.Warnings = append(response.Warnings, fmt.Sprintf("Hardware injection warning: %v", err))
		}
		if injectionResult != nil {
			// Merge injected params. A parameter the user already supplied
			// stays as-is: hardware injection must not override an explicit
			// user value of the same name.
			for k, v := range injectionResult.InjectedParams {
				if _, exists := translatedParams[k]; exists {
					continue
				}
				translatedParams[k] = v
			}

			// Add audit records from injection
			response.AuditRecords = append(response.AuditRecords, injectionResult.AuditRecords...)
		}
	}

	// Step 5: Build rewritten arguments
	response.RewrittenArgs = e.buildRewrittenArgs(req.OriginalArgs, targetEncoder, translatedParams, paramsToFilter, sameNameConverted, &req.HardwareCapabilities)

	// Step 6: Generate notifications
	// Notification message formats:
	//   - No encoder specified: [rffmpeg] auto-selected <target> (container <fmt>)
	//   - Auto-hw upgrade:      [rffmpeg] upgraded <original> → <target>
	//   - True fallback:        [rffmpeg] <original> unavailable, fallback to <target>
	var notificationMsg string
	switch scenario {
	case ScenarioSpecifiedEncoderUnsupportedWithAlternative, ScenarioSpecifiedEncoderUnsupportedFallbackSoftware:
		// Check if this is an auto-hw upgrade (original encoder is available and software)
		// vs a true fallback (original encoder is not available)
		originalEncoderAvailable := req.HardwareCapabilities.HasEncoder(req.SpecifiedEncoder) &&
			!req.HardwareCapabilities.IsBlacklisted(req.SpecifiedEncoder)
		if req.AutoHW && originalEncoderAvailable && !req.SpecifiedEncoder.IsHardware() {
			// Auto-hw upgrade: software encoder upgraded to hardware
			notificationMsg = fmt.Sprintf("[rffmpeg] upgraded %s → %s",
				e.formatEncoder(req.SpecifiedEncoder),
				targetEncoder)
		} else {
			// True fallback: encoder not available, using alternative
			notificationMsg = fmt.Sprintf("[rffmpeg] %s unavailable, fallback to %s",
				e.formatEncoder(req.SpecifiedEncoder),
				targetEncoder)
		}
	case ScenarioUnspecifiedEncoderWithHW, ScenarioUnspecifiedEncoderNoHW:
		// No encoder specified: the target family came from the output
		// container, so the line records that container (C-74).
		notificationMsg = fmt.Sprintf("[rffmpeg] auto-selected %s (container %s)", targetEncoder, containerFormat)

	default:
		notificationMsg = fmt.Sprintf(
			"[rffmpeg] %s -> %s (%s)",
			e.formatEncoder(req.SpecifiedEncoder),
			targetEncoder,
			scenarioInfo.Description,
		)
	}
	e.notify(response, NotificationLevelInfo, notificationMsg)

	// Parameter report for the encoder the rewrite selected, so an upgrade
	// never hides what happened to the user's own encoder parameters.
	if paramFateReport != "" {
		e.notify(response, NotificationLevelInfo, paramFateReport)
	}

	// Record final audit summary
	if e.auditRecorder != nil {
		for _, record := range response.AuditRecords {
			recordCopy := record
			if err := e.auditRecorder.Record(ctx, &recordCopy); err != nil {
				response.Warnings = append(response.Warnings, fmt.Sprintf("Audit recording warning: %v", err))
			}
		}
	}

	return response, nil
}

// recordAudit appends an audit record to the slice.
func (e *EngineCoordinator) recordAudit(records *[]AuditRecord, record AuditRecord) {
	*records = append(*records, record)
}

// notify generates a notification.
func (e *EngineCoordinator) notify(response *EncoderRewriteResponse, level NotificationLevel, message string) {
	notification := Notification{
		Timestamp: time.Now(),
		Level:     level,
		Message:   message,
	}
	response.Notifications = append(response.Notifications, notification)

	// Send to notifier if enabled
	if e.notifier != nil && e.config.EnableNotifications && !e.config.SilentMode {
		_ = e.notifier.Notify(context.Background(), &notification)
	}
}

// formatEncoder returns a human-readable encoder name.
func (e *EngineCoordinator) formatEncoder(enc encoder.EncoderFamily) string {
	if enc == "" {
		return "(none)"
	}
	return string(enc)
}

// formatParamFateReport summarizes what translation did to each user-supplied
// encoder parameter, e.g.
//
//	[rffmpeg] h264_qsv params: -crf 23 → -global_quality 23, -preset fast → -preset 6
//
// A parameter the mapping table declares unsupported by the target encoder is
// called out ("not supported by <encoder>") instead of vanishing with the
// encoder change. Parameters without a translation rule (audio options,
// unknown flags) are passed through untouched and omitted: the report covers
// only the parameters the translator decided on. Returns "" when it decided
// on none.
func formatParamFateReport(records []AuditRecord, translatedParams map[string]string, targetEncoder encoder.EncoderFamily) string {
	parts := make([]string, 0, len(records))
	for _, record := range records {
		// Hardware injections are not user parameters: they are identified by
		// ConverterUsedHardwareInjection and only configure the target encoder.
		if record.SourceParam == "" || record.Reason == encoder.ConverterUsedHardwareInjection {
			continue
		}
		// A failed translation never took effect: the translator keeps the
		// original parameter (a converter may still have returned a value
		// alongside its error), so reporting it as an applied mapping would
		// claim a rewrite that did not happen.
		if !record.Success {
			continue
		}
		source := formatParamToken(record.SourceParam, record.SourceValue)
		switch {
		case record.TargetParam != "" && record.TargetValue != "":
			if record.TargetParam == record.SourceParam && record.TargetValue == record.SourceValue {
				parts = append(parts, source)
				continue
			}
			parts = append(parts, fmt.Sprintf("%s → %s", source, formatParamToken(record.TargetParam, record.TargetValue)))
		case record.TargetParam == "" && translatedParams[record.SourceParam] == "":
			// Declared unsupported by the mapping table, so it is absent from
			// the translated parameter set and has no effect on this encoder.
			parts = append(parts, fmt.Sprintf("%s (not supported by %s)", source, targetEncoder))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return fmt.Sprintf("[rffmpeg] %s params: %s", targetEncoder, strings.Join(parts, ", "))
}

// formatParamToken renders a parameter as "-name value", or just "-name" when
// it carries no value.
func formatParamToken(name, value string) string {
	if value == "" {
		return "-" + name
	}
	return fmt.Sprintf("-%s %s", name, value)
}

// globalInitParamNames lists ffmpeg global initialization parameters that must
// appear before the first input file. Unlike encoder-specific parameters
// (which follow -c:v), these configure hardware device initialization and
// hardware-accelerated decoding and must be set early in the command line.
var globalInitParamNames = []string{
	"init_hw_device",
	"hwaccel",
	"hwaccel_output_format",
}

// isGlobalInitParam reports whether paramName is a global initialization param.
func isGlobalInitParam(paramName string) bool {
	for _, gp := range globalInitParamNames {
		if paramName == gp {
			return true
		}
	}
	return false
}

// buildRewrittenArgs constructs the rewritten FFmpeg arguments.
// paramsToFilter contains original encoder parameters that should be removed
// from the args (these were translated to different parameter names).
// sameNameConverted maps parameters that kept their name but had their value
// converted by a translation rule (e.g., x264 "preset fast" -> NVENC "p5").
func (e *EngineCoordinator) buildRewrittenArgs(originalArgs []string, targetEncoder encoder.EncoderFamily, params map[string]string, paramsToFilter map[string]string, sameNameConverted map[string]string, hwCaps *HardwareCapabilities) []string {
	// No video output or an inline "=" encoder option: never select, replace,
	// or inject a video encoder.
	if HasNoVideoOutput(originalArgs) || HasInlineVideoEncoderSyntax(originalArgs) {
		return originalArgs
	}

	result := make([]string, 0, len(originalArgs)+len(params)+2)

	// Collect global initialization args (init_hw_device, hwaccel, etc.)
	// that must be placed before the first input file.  Encoder-specific
	// params are appended later (after -c:v).  We also check the original
	// args so global init params already present are not duplicated.
	var globalInitArgs []string
	existingGlobalParams := make(map[string]bool)
	for _, paramName := range globalInitParamNames {
		if paramValue, ok := params[paramName]; ok {
			// Only prepend if not already in original args
			if !hasGlobalParam(originalArgs, paramName) {
				globalInitArgs = append(globalInitArgs, fmt.Sprintf("-%s", paramName), paramValue)
			}
		}
		// Track params that exist in original args
		if hasGlobalParam(originalArgs, paramName) {
			existingGlobalParams[paramName] = true
		}
	}

	// Prepend global init args at the very beginning (before everything)
	result = append(result, globalInitArgs...)

	// Encoder selections found in the original args, keyed by token index.
	encoderFlags := ParseVideoEncoderFlags(originalArgs, hwCaps)
	encoderFlagAt := make(map[int]VideoEncoderFlag, len(encoderFlags))
	for _, flag := range encoderFlags {
		encoderFlagAt[flag.Index] = flag
	}
	primaryEncoder, hasPrimaryEncoder := PrimaryVideoEncoderFlag(encoderFlags)

	// Track encoder params we've seen (including global params we already handled)
	seenParams := make(map[string]bool)
	for paramName := range params {
		if isGlobalInitParam(paramName) {
			seenParams[paramName] = true // Global params already handled above
		}
	}
	// Mark any global param already present in original args
	for paramName := range existingGlobalParams {
		seenParams[paramName] = true
	}
	// Never re-emit a video codec param from the params map at the tail (a
	// leaked "c:v"/"codec:v"/"vcodec" key would silently re-add the original
	// encoder after the rewritten one).
	markCodecParamSeen := func(name string) {
		seenParams[name] = true
		if idx := strings.IndexByte(name, ':'); idx >= 0 {
			seenParams[name[:idx]] = true
		}
	}
	for _, name := range []string{"c", "codec", "c:v", "codec:v", "vcodec"} {
		markCodecParamSeen(name)
	}
	for _, flag := range encoderFlags {
		markCodecParamSeen(flag.Name)
	}

	skipNext := false
	passthrough := false
	for i, arg := range originalArgs {
		if skipNext {
			skipNext = false
			continue
		}
		if passthrough {
			result = append(result, arg)
			continue
		}
		if arg == "--" {
			passthrough = true
			result = append(result, arg)
			continue
		}

		// Positional argument: either the value of the previous flag or
		// an input/output path. It is never a parameter flag.
		if !strings.HasPrefix(arg, "-") {
			result = append(result, arg)
			continue
		}

		// Handle every video encoder spelling: -c:v / -codec:v (with an
		// optional stream specifier), -vcodec, and the general -c / -codec
		// when it names a video encoder. Only the primary selection is
		// rewritten: it is the last explicit declaration, so earlier
		// same-specifier declarations are inert under ffmpeg's later-wins
		// rule. Every other selection — including a general "-c copy" — is
		// kept verbatim.
		if flag, ok := encoderFlagAt[i]; ok {
			rewritePrimary := hasPrimaryEncoder &&
				flag.Index == primaryEncoder.Index &&
				primaryEncoder.Value != string(targetEncoder) &&
				primaryEncoder.Value != "copy"
			if rewritePrimary {
				result = append(result, flag.RewrittenTokens(targetEncoder)...)
			} else {
				result = append(result, arg, originalArgs[i+1])
			}
			skipNext = true
			continue
		}

		// Handle encoder params that we need to filter or translate
		if len(params) > 0 || len(paramsToFilter) > 0 || len(sameNameConverted) > 0 {
			paramName := strings.TrimPrefix(arg, "-")

			// Inline args carry their own value, so they never consume the
			// next argument.
			inlineForm := strings.IndexByte(paramName, '=') != -1

			// Match tables first by FULL name (keys may contain stream
			// specifiers, e.g. "b:v", "bsf:v"), then fall back to the base
			// name with any inline value and specifier stripped
			// (e.g. -crf=23 -> crf, -crf:v -> crf).
			fullName := paramName
			if idx := strings.IndexByte(fullName, '='); idx != -1 {
				fullName = fullName[:idx]
			}
			baseName := fullName
			if idx := strings.IndexByte(baseName, ':'); idx != -1 {
				baseName = baseName[:idx]
			}

			// Lookup helper: try full name first, then base name.
			lookup := func(m map[string]string) (string, bool) {
				if v, ok := m[fullName]; ok {
					return v, true
				}
				if v, ok := m[baseName]; ok {
					return v, true
				}
				return "", false
			}
			markSeen := func() {
				seenParams[fullName] = true
				seenParams[baseName] = true
			}

			if _, exists := lookup(paramsToFilter); exists {
				if !inlineForm {
					// Separate-value form: consume the value so it isn't
					// mistaken for a flag. ffmpeg accepts values that start
					// with '-' ("-ss -5"), so the next token is the value
					// regardless of its shape.
					if i+1 < len(originalArgs) {
						skipNext = true
					}
				}
				// Translated to a different name: drop here; the translated
				// form is re-added below from the params map. Inline forms
				// ("-crf=23") carry their own value and need no skipNext —
				// skipping would swallow the output path.
				markSeen()
				continue
			}

			if convertedValue, found := lookup(sameNameConverted); found {
				// Same-name param whose value was converted by a translation
				// rule (e.g., x264 "preset fast" -> NVENC "p5"). Only the
				// separate-value form is rewritten: ffmpeg rejects encoder
				// options written as "-preset=<value>", so rewriting an inline
				// value would put a string the user never typed into ffmpeg's
				// error message and still fail.
				markSeen()
				if !inlineForm {
					result = append(result, arg)
					if i+1 < len(originalArgs) {
						result = append(result, convertedValue)
						skipNext = true
					}
					continue
				}
			}

			if _, exists := lookup(params); exists {
				// No translation rule: keep the original occurrence as-is.
				markSeen()
			}
		}

		result = append(result, arg)
	}

	// Add encoder if not already added.
	// FFmpeg positional option semantics: per-file options apply to the NEXT
	// file.  If we append -c:v after the output path, there is no next file
	// and FFmpeg falls back to its default encoder (e.g. libx264).  We must
	// insert -c:v BEFORE the output path for it to take effect.
	if !hasPrimaryEncoder {
		result = insertBeforeOutputPath(result, []string{"-c:v", string(targetEncoder)})
	}

	// Add translated params (skip global init params already prepended).
	// FFmpeg per-file options apply to the NEXT file, so they must be placed
	// BEFORE the output path — appending after it silently ignores them.
	var newParams []string
	for paramName, paramValue := range params {
		if seenParams[paramName] {
			continue
		}
		// An empty value would emit "-flag ''" and swallow the next token
		// in the command line. Never output empty-valued params.
		if paramValue == "" {
			continue
		}
		newParams = append(newParams, fmt.Sprintf("-%s", paramName), paramValue)
	}
	if len(newParams) > 0 {
		result = insertBeforeOutputPath(result, newParams)
	}

	// A VAAPI encoder takes hardware surfaces. The device parameter alone does
	// not convert software frames, so an explicit single-frame probe fails
	// with "Impossible to convert between the formats" on a node that can
	// encode; the filter graph must upload the frames.
	if isVAAPIEncoder(targetEncoder) {
		result = EnsureVAAPIUploadFilter(result)
	}

	return result
}

// isVAAPIEncoder reports whether the encoder needs VAAPI hardware surfaces.
func isVAAPIEncoder(enc encoder.EncoderFamily) bool {
	return strings.HasSuffix(string(enc), "_vaapi")
}

// EnsureVAAPIUploadFilter appends the software-frame upload the VAAPI encoder
// needs. The user's own filter graph is extended, never replaced (C-73); an
// explicit hwupload or a hardware-frame decode source is left untouched.
// A complex filter graph owns the streams, so neither -vf is added nor an
// existing one edited: ffmpeg refuses a job that mixes simple and complex
// filtering for the same stream.
func EnsureVAAPIUploadFilter(args []string) []string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-hwaccel_output_format" && i+1 < len(args) && strings.Contains(args[i+1], "vaapi") {
			return args
		}
		if strings.HasPrefix(args[i], "-filter_complex") {
			return args
		}
	}
	lastFilter := -1
	for i := 0; i+1 < len(args); i++ {
		if !isVideoFilterFlag(args[i]) {
			continue
		}
		if strings.Contains(args[i+1], "hwupload") {
			return args
		}
		lastFilter = i
	}
	if lastFilter < 0 {
		return insertBeforeOutputPath(args, []string{"-vf", "format=nv12,hwupload"})
	}
	// ffmpeg keeps only the last simple-filter option for a stream, so the
	// upload is appended to that one instead of an earlier one it cannot
	// influence.
	result := append([]string(nil), args...)
	result[lastFilter+1] = args[lastFilter+1] + ",format=nv12,hwupload"
	return result
}

// isVideoFilterFlag reports whether the token selects the video filter graph.
func isVideoFilterFlag(arg string) bool {
	return arg == "-vf" || arg == "-filter:v" || strings.HasPrefix(arg, "-filter:v:")
}

// isBooleanFlagArg reports whether arg ("-flag" form) is a boolean FFmpeg
// flag or uses the inline "-flag=value" form; neither consumes the next
// argument. Arity comes from the generated table in pkg/ffmpegopts.
func isBooleanFlagArg(arg string) bool {
	return ffmpegopts.IsBoolean(arg)
}

// findOutputFilePos returns the index of the output file within args: the
// last positional (no leading '-') argument that is NOT the value of a
// preceding value-taking flag. Arity comes from the generated table in
// pkg/ffmpegopts: boolean flags and inline "=value" forms never consume the
// next argument, while every value-taking option consumes it unconditionally
// — ffmpeg accepts values that begin with '-' ("-map -0:a", "-ss -5"), and
// leaving such a value unpaired makes it look like a flag that swallows the
// real output path.
func findOutputFilePos(args []string) int {
	outputPos := -1
	expectValue := false
	for i, arg := range args {
		if expectValue {
			expectValue = false
			continue
		}
		if strings.HasPrefix(arg, "-") && arg != "-" && !isBooleanFlagArg(arg) {
			if i+1 < len(args) {
				expectValue = true
			}
			continue
		}
		outputPos = i
	}
	return outputPos
}

// InsertBeforeOutputPath inserts tokens immediately before the output path,
// where ffmpeg applies per-file output options. Callers that build arguments
// outside the rewrite engine (a retry switching encoders) use the same rule.
func InsertBeforeOutputPath(args []string, tokens []string) []string {
	return insertBeforeOutputPath(args, tokens)
}

// insertBeforeOutputPath inserts toInsert before the output file in args.
// If no output file is found, the items are appended at the end.
func insertBeforeOutputPath(args []string, toInsert []string) []string {
	insertPos := findOutputFilePos(args)
	if insertPos < 0 || insertPos >= len(args) {
		return append(args, toInsert...)
	}
	result := make([]string, 0, len(args)+len(toInsert))
	result = append(result, args[:insertPos]...)
	result = append(result, toInsert...)
	result = append(result, args[insertPos:]...)
	return result
}

// hasGlobalParam checks if a global initialization parameter exists in args.
func hasGlobalParam(args []string, paramName string) bool {
	for i, arg := range args {
		// Check -param value or -param=value format
		clean := strings.TrimPrefix(arg, "-")
		if eqIdx := strings.Index(clean, "="); eqIdx >= 0 {
			if clean[:eqIdx] == paramName {
				return true
			}
		} else if clean == paramName && i+1 < len(args) {
			return true
		}
	}
	return false
}

// RewriteSync performs a synchronous rewrite with simplified input.
// This is a convenience method for simple use cases.
func (e *EngineCoordinator) RewriteSync(ctx context.Context, originalArgs []string, hwCaps *HardwareCapabilities) ([]string, error) {
	req := &EncoderRewriteRequest{
		OriginalArgs:         originalArgs,
		HardwareCapabilities: *hwCaps,
		EncoderParams:        make(map[string]string),
	}

	// Parse encoder from args
	req.SpecifiedEncoder = e.parseEncoderFromArgs(originalArgs, hwCaps)

	// Parse encoder params from args
	req.EncoderParams = e.parseEncoderParamsFromArgs(originalArgs, hwCaps)

	response, err := e.Rewrite(ctx, req)
	if err != nil {
		return nil, err
	}

	if len(response.Errors) > 0 {
		return nil, fmt.Errorf("%s: %s", response.Errors[0].Code, response.Errors[0].Message)
	}

	return response.RewrittenArgs, nil
}

// parseEncoderFromArgs extracts the specified encoder from FFmpeg arguments.
func (e *EngineCoordinator) parseEncoderFromArgs(args []string, hwCaps *HardwareCapabilities) encoder.EncoderFamily {
	flags := ParseVideoEncoderFlags(args, hwCaps)
	flag, ok := PrimaryVideoEncoderFlag(flags)
	if !ok {
		return ""
	}
	return encoder.EncoderFamily(flag.Value)
}

// parseEncoderParamsFromArgs extracts encoder parameters from FFmpeg arguments.
func (e *EngineCoordinator) parseEncoderParamsFromArgs(args []string, hwCaps *HardwareCapabilities) map[string]string {
	params := make(map[string]string)

	// Encoder selections are handled by the rewrite, never as parameters.
	encoderArgs := make(map[int]bool)
	for _, flag := range ParseVideoEncoderFlags(args, hwCaps) {
		encoderArgs[flag.Index] = true
		encoderArgs[flag.Index+1] = true
	}

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if encoderArgs[i] {
			continue
		}
		if HasInlineVideoEncoderSyntax(args[i : i+1]) {
			continue
		}

		// Handle -param value or -param=value
		if strings.HasPrefix(arg, "-") {
			paramName := strings.TrimPrefix(arg, "-")

			// Check for = syntax
			if strings.Contains(paramName, "=") {
				parts := strings.SplitN(paramName, "=", 2)
				params[parts[0]] = parts[1]
				continue
			}

			// Check if next arg is the value. Arity, not the value's shape,
			// decides: values may begin with '-' ("-ss -5"), and a boolean
			// flag never takes one.
			if !ffmpegopts.IsBoolean(paramName) && i+1 < len(args) {
				params[paramName] = args[i+1]
				i++ // Skip value
			}
		}
	}

	return params
}

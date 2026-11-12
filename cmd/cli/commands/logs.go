package commands

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"whereiseveryone/internal/logview"
	"whereiseveryone/internal/mongo"
	"whereiseveryone/pkg/env"
	"whereiseveryone/pkg/id"
)

const (
	logSourceAll    = "all"
	logSourceServer = "server"
	logActionExport = "export"
	logActionFollow = "follow"
	logActionShow   = "show"
	logFormatJSON   = "json"
)

type logOptions struct {
	sources, containers, files []string
	since, until, format       string
	query                      logview.Query
	offline                    bool
}

func (c *commandApp) newLogsCommand() *cobra.Command {
	opts := &logOptions{}
	command := &cobra.Command{Use: "logs", Short: "Browse server logs and uploaded app diagnostics (read-only)"}
	flags := command.PersistentFlags()
	flags.StringSliceVar(&opts.sources, "source", []string{logSourceAll}, "Sources: all,server,app,proxy,database,host")
	flags.StringArrayVar(&opts.containers, "container", nil, "Docker source=container; repeat for multiple containers")
	flags.StringArrayVar(&opts.files, "file", nil, "File source=path; repeat for JSON/JSONL/text files")
	flags.BoolVar(&opts.offline, "offline", false, "Use only explicit files/containers; skip Mongo and default Docker")
	flags.StringVar(&opts.since, "since", "1h", "Receipt/log time: duration ago or RFC3339 timestamp")
	flags.StringVar(&opts.until, "until", "", "End time: duration ago or RFC3339 timestamp")
	flags.IntVar(&opts.query.Limit, "limit", 200, "Maximum snapshot rows across all sources (1-2000)")
	flags.IntVar(&opts.query.ScanLimit, "scan-limit", 10000, "Physical tail lines per Docker/file source (1-100000)")
	flags.StringVar(&opts.query.Level, "level", "", "Minimum severity: trace,debug,info,warn,error,fatal")
	flags.StringSliceVar(&opts.query.Types, "type", nil, "Event types, e.g. fatal,error,battery,request,log")
	flags.StringVar(&opts.query.UserID, "user-id", "", "Exact account ObjectID")
	flags.StringVar(&opts.query.Component, "component", "", "Exact component")
	flags.StringVar(&opts.query.AppVersion, "app-version", "", "Exact app version")
	flags.StringVar(&opts.query.TrackingMode, "tracking-mode", "", "Exact app tracking mode")
	flags.StringVar(&opts.query.RequestID, "request-id", "", "Exact server correlation ID")
	flags.StringVar(&opts.query.EventID, "event-id", "", "Exact event ID")
	flags.IntVar(&opts.query.Status, "status", 0, "Exact HTTP status")
	flags.StringVar(&opts.query.Contains, "contains", "", "Case-insensitive message/error substring")
	flags.StringVar(&opts.format, "format", "", "Output: table, json (full details), or jsonl")
	for _, name := range []string{"list", logActionShow, logActionFollow, logActionExport, "view"} {
		leaf := &cobra.Command{Use: name, Short: logCommandDescription(name), Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error { return c.runLogs(cmd, opts) }}
		if name == logActionShow {
			leaf.Use, leaf.Args = "show EVENT_ID", cobra.ExactArgs(1)
			leaf.RunE = func(cmd *cobra.Command, args []string) error {
				opts.query.EventID = args[0]
				return c.runLogs(cmd, opts)
			}
		}
		command.AddCommand(leaf)
	}
	return command
}

func logCommandDescription(name string) string {
	switch name {
	case "list":
		return "List newest matching entries"
	case logActionShow:
		return "Show full event details (combine with --user-id for app UUIDs)"
	case logActionFollow:
		return "Follow incoming events until Ctrl-C"
	case logActionExport:
		return "Export a bounded snapshot as JSONL"
	default:
		return "Browse a bounded snapshot interactively in lnav"
	}
}

func (c *commandApp) runLogs(cmd *cobra.Command, opts *logOptions) error {
	now := c.timer.Now().UTC()
	if err := opts.validate(now, cmd.Name()); err != nil {
		return err
	}
	sources, closeSources, err := c.logSources(cmd, opts)
	if err != nil {
		return err
	}
	defer closeSources()
	if cmd.Name() == logActionFollow {
		format := opts.format
		followErr := logview.FollowAll(cmd.Context(), sources, opts.query, func(entry logview.Entry) error {
			return logview.WriteArrival(cmd.OutOrStdout(), entry, format)
		})
		if followErr != nil {
			return fmt.Errorf("follow logs: %w", followErr)
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 30*time.Second)
	defer cancel()
	entries := make([]logview.Entry, 0)
	for _, source := range sources {
		batch, readErr := source.List(ctx, opts.query)
		if readErr != nil {
			return fmt.Errorf("read log source: %w", readErr)
		}
		entries = append(entries, batch...)
	}
	entries = logview.Newest(entries, opts.query.Limit)
	if cmd.Name() == "view" {
		err = logview.View(cmd.Context(), entries, cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr())
	} else {
		err = logview.WriteEntries(cmd.OutOrStdout(), entries, opts.format)
	}
	if err != nil {
		return fmt.Errorf("display logs: %w", err)
	}
	return nil
}

func (o *logOptions) validate(now time.Time, action string) error {
	o.query.Sources = o.sources
	if o.query.Limit < 1 || o.query.Limit > 2000 || o.query.ScanLimit < 1 || o.query.ScanLimit > 100000 {
		return errors.New("limit must be 1-2000 and scan-limit must be 1-100000")
	}
	if o.query.Level != "" && logview.LevelRank(o.query.Level) < 0 {
		return errors.New("unsupported log level")
	}
	if len(o.sources) == 0 {
		return errors.New("select at least one source")
	}
	for _, source := range o.sources {
		if !validLogSource(source) && source != logSourceAll {
			return fmt.Errorf("unsupported source %q", source)
		}
	}
	if o.query.UserID != "" {
		userID, err := id.FromString(o.query.UserID)
		if err != nil || userID == id.ZeroID {
			return errors.New("user-id must be a nonzero account ObjectID")
		}
		o.query.UserID = userID.Hex()
	}
	if err := o.validateTime(now, action); err != nil {
		return err
	}
	if o.query.Status != 0 && (o.query.Status < 100 || o.query.Status > 599) {
		return errors.New("status must be 100-599")
	}
	if o.format == "" {
		switch action {
		case logActionShow:
			o.format = logFormatJSON
		case logActionExport:
			o.format = "jsonl"
		default:
			o.format = "table"
		}
	}
	if !slices.Contains([]string{"table", logFormatJSON, "jsonl"}, o.format) {
		return errors.New("format must be table, json, or jsonl")
	}
	if action == logActionFollow && o.format == logFormatJSON {
		return errors.New("follow requires table or jsonl; use jsonl for a continuous JSON stream")
	}
	if o.offline && len(o.files)+len(o.containers) == 0 {
		return errors.New("offline requires at least one --file or --container")
	}
	return nil
}

func (o *logOptions) validateTime(now time.Time, action string) error {
	var err error
	if o.query.Since, err = parseLogTime(o.since, now); err != nil {
		return fmt.Errorf("invalid since: %w", err)
	}
	o.query.Until = now
	if action == logActionFollow {
		o.query.Until = time.Time{}
		if o.until != "" {
			return errors.New("until is not supported by follow")
		}
	} else if o.until != "" {
		if o.query.Until, err = parseLogTime(o.until, now); err != nil {
			return fmt.Errorf("invalid until: %w", err)
		}
	}
	if !o.query.Until.IsZero() && o.query.Since.After(o.query.Until) {
		return errors.New("since must not be after until")
	}
	return nil
}

func parseLogTime(value string, now time.Time) (time.Time, error) {
	if duration, err := time.ParseDuration(value); err == nil {
		if duration < 0 {
			return time.Time{}, errors.New("duration must not be negative")
		}
		return now.Add(-duration), nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, errors.New("use a duration such as 2h or an RFC3339 timestamp")
	}
	return parsed.UTC(), nil
}

func validLogSource(value string) bool {
	return slices.Contains([]string{logSourceServer, "app", "proxy", "database", "host"}, value)
}

func (c *commandApp) logSources(cmd *cobra.Command, opts *logOptions) ([]logview.Source, func(), error) {
	sources := make([]logview.Source, 0)
	configured := make(map[string]bool)
	selected := func(name string) bool {
		return slices.Contains(opts.sources, logSourceAll) || slices.Contains(opts.sources, name)
	}
	for _, group := range []struct {
		values []string
		file   bool
	}{{opts.containers, false}, {opts.files, true}} {
		for _, value := range group.values {
			name, target, ok := strings.Cut(value, "=")
			if !ok || !validLogSource(name) || target == "" || (!group.file && !validContainer(target)) {
				return nil, func() {}, fmt.Errorf("invalid source mapping %q; use source=path or source=container", value)
			}
			configured[name] = true
			if !group.file && !selected(name) {
				continue
			}
			source := &logview.TextSource{Name: name, Warnings: cmd.ErrOrStderr()}
			if group.file {
				source.File = target
			} else {
				source.Container = target
			}
			sources = append(sources, source)
		}
	}
	if !opts.offline && selected(logSourceServer) && !configured[logSourceServer] {
		sources = append(sources, &logview.TextSource{
			Name: logSourceServer, Container: "goserver", Warnings: cmd.ErrOrStderr(),
		})
	}
	closeSources := func() {}
	if !opts.offline && selected("app") && !configured["app"] {
		source, closeMongo, err := c.appLogSource(cmd.Context(), cmd.Flag("config").Value.String())
		if err != nil {
			return nil, closeSources, err
		}
		sources, closeSources = append(sources, source), closeMongo
	}
	for _, name := range opts.sources {
		if name != logSourceAll && name != "app" && name != logSourceServer && !configured[name] && len(opts.files) == 0 {
			closeSources()
			return nil, func() {}, fmt.Errorf("source %s needs --container %s=name or --file %s=path", name, name, name)
		}
	}
	if len(sources) == 0 {
		closeSources()
		return nil, func() {}, errors.New("no log sources selected; provide a matching --file or --container")
	}
	return sources, closeSources, nil
}

func (c *commandApp) appLogSource(parent context.Context, path string) (logview.Source, func(), error) {
	handler, err := env.NewHandler(path)
	if err != nil {
		return nil, func() {}, fmt.Errorf("load app diagnostic reader config: %w", err)
	}
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	collections, err := mongo.GetMongo(ctx, handler)
	if err != nil {
		return nil, func() {}, fmt.Errorf("connect app diagnostic reader: %w", err)
	}
	cleanup := func() {
		closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(parent), 5*time.Second)
		defer closeCancel()
		if err := collections.Disconnect(closeCtx); err != nil {
			c.logger.WithError(err).Warn("disconnect log reader")
		}
	}
	return logview.NewMongoSource(collections.Users.Database()), cleanup, nil
}

func validContainer(value string) bool {
	if strings.HasPrefix(value, "-") {
		return false
	}
	for _, character := range value {
		valid := character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' || strings.ContainsRune("_.-", character)
		if !valid {
			return false
		}
	}
	return value != ""
}

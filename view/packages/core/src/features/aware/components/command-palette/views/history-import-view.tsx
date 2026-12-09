import { PaletteFooter } from "@hydris/ui/command-palette/palette-footer";
import { ControlButton } from "@hydris/ui/controls";
import { Field, FieldContent, FieldDescription, FieldTitle } from "@hydris/ui/field";
import { Progress, ProgressIndicator, ProgressTrack } from "@hydris/ui/progress";
import { ScrollShadow } from "@hydris/ui/scroll-shadow";
import { SwitchField } from "@hydris/ui/switch-field";
import { Tag } from "@hydris/ui/tag";
import { Fragment, useEffect } from "react";
import { ScrollView, Text, View } from "react-native";

import {
  dropReview,
  type ReviewChannel,
  type ReviewFile,
  useHistoryImportStore,
} from "../../../../mission-pack/history-import-store";
import { describeRouting, importsNothing } from "../../../../mission-pack/recording-landing";
import { ErrorNotice } from "../../error-notice";

const PHASE = {
  idle: "Nothing to import",
  reading: "Reading the recording",
  review: "Choose what to import",
  importing: "Importing",
  finishing: "Finishing",
  done: "Merged into history",
  error: "Import failed",
} as const;

function added(messages: number) {
  return `${messages.toLocaleString()} added`;
}

function SectionHeading({ children }: { children: string }) {
  return (
    <Text className="text-11 text-on-surface/70 pt-4 pb-1.5 font-mono tracking-widest uppercase">
      {children}
    </Text>
  );
}

function RowDivider() {
  return <View className="bg-surface-overlay/6 h-px" />;
}

function ChannelRow({ channel, onToggle }: { channel: ReviewChannel; onToggle: () => void }) {
  const description =
    (channel.messages !== undefined ? `${channel.messages.toLocaleString()} messages · ` : "") +
    (channel.schema || "no schema");

  if (!channel.derived) {
    return (
      <SwitchField
        title={channel.topic}
        description={description}
        value={channel.checked}
        onValueChange={onToggle}
      />
    );
  }

  return (
    <Field orientation="horizontal" className="py-3">
      <FieldContent>
        <FieldTitle>{channel.topic}</FieldTitle>
        <FieldDescription>{description}</FieldDescription>
      </FieldContent>
      <Tag>Not imported</Tag>
    </Field>
  );
}

function FileReview({
  file,
  onToggle,
  onToggleRouting,
}: {
  file: ReviewFile;
  onToggle: (topic: string) => void;
  /** A routing channel's name, or null for internal entities. */
  onToggleRouting: (name: string | null) => void;
}) {
  const span =
    file.start !== undefined && file.end !== undefined
      ? `${new Date(file.start).toLocaleString()} – ${new Date(file.end).toLocaleString()}`
      : undefined;

  const routing = file.routing;

  return (
    <View className="py-3">
      <View className="gap-1">
        <Text className="text-foreground font-mono text-xs" numberOfLines={1}>
          {file.name}
        </Text>
        {span && <Text className="text-muted-foreground text-11 font-mono">{span}</Text>}
      </View>
      {routing && (routing.channels.length > 0 || routing.internal) && (
        <View>
          <SectionHeading>Entities by routing channel</SectionHeading>
          {routing.channels.map((c, i) => (
            <Fragment key={`ch-${c.name}`}>
              {i > 0 && <RowDivider />}
              <SwitchField
                title={describeRouting(c.name)}
                description="Entities routed on this channel"
                value={c.checked}
                onValueChange={() => onToggleRouting(c.name)}
              />
            </Fragment>
          ))}
          {routing.internal && (
            <>
              {routing.channels.length > 0 && <RowDivider />}
              <SwitchField
                title="Internal"
                description="Entities without routing, kept on the node they were made on"
                value={routing.internalChecked}
                onValueChange={() => onToggleRouting(null)}
              />
            </>
          )}
          {routing.channels.length > 0 && !routing.channels.some((c) => c.checked) && (
            <Text className="text-muted-foreground text-11 font-mono">
              No routing channel chosen: nothing of this file is imported.
            </Text>
          )}
          <SectionHeading>Channels of the file</SectionHeading>
        </View>
      )}
      {file.channels === null ? (
        <Text className="text-muted-foreground pt-2 font-mono text-xs">
          {file.unreadable !== undefined
            ? `Could not read this file's summary: ${file.unreadable}. All of its channels are imported.`
            : "This file has no summary (it may be cut short): its channels are seen as it is " +
              "imported, and all of them are."}
        </Text>
      ) : (
        file.channels.map((c, i) => (
          <Fragment key={c.topic}>
            {i > 0 && <RowDivider />}
            <ChannelRow channel={c} onToggle={() => onToggle(c.topic)} />
          </Fragment>
        ))
      )}
      {file.attachments > 0 && (
        <Text className="text-muted-foreground text-11 pt-2 font-mono">
          {file.attachments} artifact files, kept with the history
        </Text>
      )}
    </View>
  );
}

function Review() {
  const s = useHistoryImportStore();

  const toggle = (index: number, topic: string) =>
    useHistoryImportStore.setState({
      review: s.review.map((f, i) =>
        i !== index || !f.channels
          ? f
          : {
              ...f,
              channels: f.channels.map((c) =>
                c.topic === topic ? { ...c, checked: !c.checked } : c,
              ),
            },
      ),
    });

  const toggleRouting = (index: number, name: string | null) =>
    useHistoryImportStore.setState({
      review: s.review.map((f, i) => {
        if (i !== index || !f.routing) return f;

        const r = f.routing;

        return {
          ...f,
          routing:
            name === null
              ? { ...r, internalChecked: !r.internalChecked }
              : {
                  ...r,
                  channels: r.channels.map((c) =>
                    c.name === name ? { ...c, checked: !c.checked } : c,
                  ),
                },
        };
      }),
    });

  return (
    <View className="flex-1">
      <ScrollShadow size="sm" className="flex-1">
        <ScrollView className="flex-1" contentContainerClassName="px-4 py-2">
          <Text className="text-muted-foreground py-3 font-mono text-xs">
            What each recording holds. Channels the node does not know are kept as raw frames.
          </Text>
          {s.review.map((f, i) => (
            <FileReview
              key={`${i}-${f.name}`}
              file={f}
              onToggle={(topic) => toggle(i, topic)}
              onToggleRouting={(name) => toggleRouting(i, name)}
            />
          ))}
        </ScrollView>
      </ScrollShadow>
      <PaletteFooter>
        <ControlButton
          onPress={() => s.confirm?.()}
          label="Import"
          variant="success"
          disabled={s.review.every(importsNothing)}
          size="lg"
          fullWidth
          labelClassName="font-mono text-xs font-semibold uppercase"
        />
      </PaletteFooter>
    </View>
  );
}

export function HistoryImportView({ onClose }: { onClose: () => void }) {
  const s = useHistoryImportStore();

  // Esc, back and closing the palette all leave the view, so leaving cancels a review.
  useEffect(() => dropReview, []);

  if (s.phase === "review") return <Review />;

  const running = s.phase === "importing" || s.phase === "finishing";
  const of = s.count > 1 ? ` (${s.index + 1} of ${s.count})` : "";
  const pct = Math.round(s.share * 100);
  const known = s.share >= 0;

  return (
    <View className="flex-1">
      <ScrollShadow size="sm" className="flex-1">
        <ScrollView className="flex-1" contentContainerClassName="gap-3 px-4 py-4">
          <Text className="text-muted-foreground font-mono text-xs">
            Recordings are merged into the recorded history as the engine merges what it is sent;
            what is there is kept and the live world is untouched.
          </Text>
          <View className="gap-1.5">
            <View className="flex-row justify-between">
              <Text className="text-foreground font-sans-medium text-sm">
                {PHASE[s.phase]}
                {of}
              </Text>
              {running && known && (
                <Text className="text-muted-foreground font-mono text-xs">{pct}%</Text>
              )}
            </View>
            {s.file !== "" && (
              <Text className="text-muted-foreground font-mono text-xs" numberOfLines={1}>
                {s.file}
              </Text>
            )}
            {running && known && (
              <Progress value={pct} accessibilityLabel={`${PHASE[s.phase]}${of}`}>
                <ProgressTrack>
                  <ProgressIndicator />
                </ProgressTrack>
              </Progress>
            )}
          </View>
          {s.phase === "done" && (
            <View className="gap-1">
              <Text className="text-foreground font-mono text-xs">{added(s.messages)}</Text>
              {s.from && s.to && (
                <Text className="text-foreground font-mono text-xs">
                  {`History now spans ${new Date(s.from).toLocaleString()} – ` +
                    new Date(s.to).toLocaleString()}
                </Text>
              )}
            </View>
          )}
          {s.phase === "error" && s.index > 0 && (
            <Text className="text-foreground font-mono text-xs">
              {`${s.index} of ${s.count} merged: ${added(s.messages)}`}
            </Text>
          )}
          {s.phase === "finishing" && (
            <Text className="text-muted-foreground font-mono text-xs">
              The node finishes on its own now: closing this view does not stop it.
            </Text>
          )}
          {s.phase === "error" && s.error !== undefined && <ErrorNotice>{s.error}</ErrorNotice>}
        </ScrollView>
      </ScrollShadow>
      <PaletteFooter>
        <ControlButton
          // A cancel during the upload keeps nothing of the file. Once all of it
          // is in, the node finishes the import.
          onPress={s.phase === "importing" ? () => s.cancel?.() : onClose}
          label={s.phase === "importing" ? "Cancel" : s.phase === "finishing" ? "Hide" : "Done"}
          variant={s.phase === "done" ? "success" : "default"}
          size="lg"
          fullWidth
          labelClassName="font-mono text-xs font-semibold uppercase"
        />
      </PaletteFooter>
    </View>
  );
}

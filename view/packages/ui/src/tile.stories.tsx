import type { Decorator, Meta, StoryObj } from "@storybook/react-native-web-vite";
import { Signal } from "lucide-react-native";
import { Text, View } from "react-native";

import { Badge } from "./badge";
import { useThemeColors } from "./lib/theme";
import type { TileHeaderContent, TileHeaderSizes } from "./tile";
import { Tile, TileContent, TileFooter, TileHeader } from "./tile";

function SignalMeta({ sizes }: { sizes: TileHeaderSizes }) {
  const t = useThemeColors();

  return <Signal size={sizes.icon} strokeWidth={2} color={t.iconMuted} />;
}

const signalMeta = (sizes: TileHeaderSizes) => <SignalMeta sizes={sizes} />;

const linkQuality: TileHeaderContent = {
  name: "Link quality",
  timestamp: "12:04:31Z",
  meta: signalMeta,
};

const badgeMeta: TileHeaderContent = {
  name: "Engine",
  meta: () => (
    <Badge variant="success" size="sm">
      Nominal
    </Badge>
  ),
};

function inBox(className: string): Decorator {
  return (Story) => (
    <View className={className}>
      <Story />
    </View>
  );
}

const tileBox = inBox("bg-muted h-40 w-72 p-2");

const headerBox = inBox("w-80");

const meta = {
  title: "UI/Containers and surfaces/Tile",
  component: Tile,
  subcomponents: { TileHeader, TileContent, TileFooter },
  argTypes: { children: { control: false }, className: { control: "text" } },
  render: (args) => (
    <Tile {...args}>
      <TileContent>
        <Text className="font-sans-medium text-13 text-foreground">Tile content</Text>
        <Text className="text-11 text-foreground font-sans">Inset by the tile's padding</Text>
      </TileContent>
    </Tile>
  ),
} satisfies Meta<typeof Tile>;

export default meta;

type Story = StoryObj<typeof meta>;

export const Default: Story = { decorators: [tileBox] };

export const OverflowingContentClips: Story = {
  decorators: [tileBox],
  render: (args) => (
    <Tile {...args}>
      <TileContent>
        {Array.from({ length: 12 }, (_, i) => (
          <Text key={i} className="text-13 text-foreground font-sans">
            Track {i + 1} TANGO {20 + i}
          </Text>
        ))}
      </TileContent>
    </Tile>
  ),
};

export const WithHeaderAndFooter: Story = {
  decorators: [tileBox],
  render: (args) => (
    <Tile {...args}>
      <TileHeader content={linkQuality} />
      <TileContent className="items-center justify-center">
        <Text className="font-sans-semibold text-foreground text-lg">-71 dBm</Text>
      </TileContent>
      <TileFooter>
        <Badge variant="neutral" size="sm">
          Recorded
        </Badge>
      </TileFooter>
    </Tile>
  ),
};

export const Header: Story = {
  decorators: [headerBox],
  render: () => <TileHeader content={{ name: "Battery" }} />,
};

export const HeaderWithTimestampAndMeta: Story = {
  decorators: [headerBox],
  render: () => <TileHeader content={linkQuality} />,
};

export const HeaderBadgeAsMeta: Story = {
  decorators: [headerBox],
  render: () => <TileHeader content={badgeMeta} />,
};

export const HeaderLongNameInNarrowContainer: Story = {
  decorators: [inBox("w-56"), headerBox],
  render: () => (
    <TileHeader content={{ name: "Perimeter radar station 04 coverage", timestamp: "12:04:31Z" }} />
  ),
};

export const HeaderCustomSizes: Story = {
  decorators: [headerBox],
  render: () => (
    <TileHeader
      sizes={{ name: 18, text: 15, icon: 20, gap: 12 }}
      content={{ name: "Altitude", timestamp: "12:04:31Z", meta: signalMeta }}
    />
  ),
};

export const HeaderMissingName: Story = {
  decorators: [headerBox],
  render: () => <TileHeader content={{ name: undefined, timestamp: "12:04:31Z" }} />,
};

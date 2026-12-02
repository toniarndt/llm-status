package menubar

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Cocoa
#include <stdlib.h>
#include <string.h>
#import <Cocoa/Cocoa.h>

static NSStatusItem *statusItem;
static NSMenu *menu;
static const CGFloat columnGap = 5;
// Width of a graph plot in the menu.
static const CGFloat menuValueTab = 240;

@class GraphView;

// Graph menu items: LLM, version line (see the graph indexes in Go).
#define graphCount 2
static GraphView *graphViews[graphCount];
// Roughly the left inset of menu item text, so graphs line up with Quit.
static const CGFloat graphInset = 16;
static const CGFloat graphPlotHeight = 36;
static const CGFloat graphBarsHeight = 12;
static const CGFloat graphFooterHeight = 14;
static const CGFloat capacityBarWidth = 80;

static NSColor *toneColor(NSString *tone);
static NSArray *arrayOrEmpty(id value);

static NSDictionary *barAttributes(NSColor *color) {
	NSFont *font = [NSFont monospacedDigitSystemFontOfSize:9 weight:NSFontWeightRegular];
	return @{NSFontAttributeName: font, NSForegroundColorAttributeName: color};
}

// The widest of texts in the menu bar font; "" for none.
static NSString *widestText(NSArray<NSString *> *texts) {
	NSDictionary *attributes = barAttributes(NSColor.labelColor);
	NSString *widest = @"";
	for (NSString *text in texts) {
		if ([text sizeWithAttributes:attributes].width > [widest sizeWithAttributes:attributes].width) {
			widest = text;
		}
	}
	return widest;
}

// Width of text, at least that of reserved, so the item does not resize on every update.
static CGFloat fittedWidth(NSString *text, NSString *reserved, NSDictionary *attributes) {
	return ceil(MAX([text sizeWithAttributes:attributes].width, [reserved sizeWithAttributes:attributes].width));
}

// Draws two lines on top of each other, centered vertically.
static void drawStacked(NSString *top, NSString *bottom, CGFloat x, CGFloat height,
		NSDictionary *topAttributes, NSDictionary *bottomAttributes) {
	CGFloat lineHeight = [@"0" sizeWithAttributes:topAttributes].height;
	CGFloat bottomY = (height - 2 * lineHeight) / 2;
	[bottom drawAtPoint:NSMakePoint(x, bottomY) withAttributes:bottomAttributes];
	[top drawAtPoint:NSMakePoint(x, bottomY + lineHeight) withAttributes:topAttributes];
}

// Renders one column per entry of the llm array (llmColumn in Go), like
// "Qwen3.8-27B/GEN 2.5K 65t/s". Normally it is a template image, so macOS tints
// it for light mode, dark mode and the highlighted state. When a value has a
// tone, the image is drawn in color instead: dynamic label color for the text,
// green for LLM activity and yellow for a model that is loading or stalled.
static NSImage *renderStatus(NSDictionary *bar) {
	// Each column: top line, bottom line, the text whose width it reserves (the
	// widest of its reserve, so it keeps its width while the numbers change), and
	// the value's tone.
	NSMutableArray<NSArray<NSString *> *> *columns = [NSMutableArray array];
	for (NSDictionary *llm in arrayOrEmpty(bar[@"llm"])) {
		[columns addObject:@[llm[@"label"] ?: @"", llm[@"value"] ?: @"", widestText(arrayOrEmpty(llm[@"reserve"])), llm[@"tone"] ?: @""]];
	}

	BOOL colored = NO;
	for (NSArray<NSString *> *column in columns) {
		colored = colored || column[3].length > 0;
	}
	// Template images take their shape from alpha only, so black is just a mask.
	NSDictionary *attributes = barAttributes(colored ? NSColor.labelColor : NSColor.blackColor);

	NSMutableArray<NSNumber *> *widths = [NSMutableArray array];
	CGFloat width = columnGap * (columns.count - 1);
	for (NSArray<NSString *> *column in columns) {
		CGFloat columnWidth = MAX(fittedWidth(column[0], column[2], attributes), fittedWidth(column[1], column[2], attributes));
		[widths addObject:@(columnWidth)];
		width += columnWidth;
	}
	CGFloat height = NSStatusBar.systemStatusBar.thickness;

	NSImage *image = [NSImage imageWithSize:NSMakeSize(width, height) flipped:NO drawingHandler:^BOOL(NSRect rect) {
		CGFloat x = 0;
		for (NSUInteger i = 0; i < columns.count; i++) {
			NSString *tone = columns[i][3];
			NSDictionary *valueAttributes = tone.length > 0 ? barAttributes(toneColor(tone)) : attributes;
			drawStacked(columns[i][0], columns[i][1], x, height, attributes, valueAttributes);
			x += widths[i].doubleValue + columnGap;
		}
		return YES;
	}];
	image.template = !colored;
	return image;
}

static void showStatus(NSDictionary *bar) {
	statusItem.button.image = renderStatus(bar);
	NSMutableArray<NSString *> *parts = [NSMutableArray array];
	for (NSDictionary *llm in arrayOrEmpty(bar[@"llm"])) {
		[parts addObject:[NSString stringWithFormat:@"%@ %@", llm[@"label"] ?: @"", llm[@"value"] ?: @""]];
	}
	[statusItem.button setAccessibilityLabel:[parts componentsJoinedByString:@", "]];
}

// While the menu is open the item is only redrawn at the same width: macOS
// closes the menu when the item changes its width, which a new value can do
// (another model, a wider value). Such an update waits here and is shown when
// the menu closes; one of the same width, like a timer counting, shows at once.
static BOOL menuOpen = NO;
static NSDictionary *pendingBar;

static void updateStatus(NSDictionary *bar) {
	if (menuOpen && renderStatus(bar).size.width != statusItem.button.image.size.width) {
		pendingBar = bar;
		return;
	}
	pendingBar = nil;
	showStatus(bar);
}

@interface MenuDelegate : NSObject <NSMenuDelegate>
@end

@implementation MenuDelegate
- (void)menuWillOpen:(NSMenu *)openedMenu {
	menuOpen = YES;
}
- (void)menuDidClose:(NSMenu *)closedMenu {
	menuOpen = NO;
	if (pendingBar != nil) {
		showStatus(pendingBar);
		pendingBar = nil;
	}
}
@end

static MenuDelegate *menuDelegate;

// Draws values (oldest first) as a line with a light fill below, scaled to peak.
static void drawSeries(NSArray<NSNumber *> *values, CGFloat peak, NSRect plot, NSColor *color) {
	if (values.count < 2 || peak <= 0) {
		return;
	}
	CGFloat step = plot.size.width / (values.count - 1);
	NSBezierPath *line = [NSBezierPath bezierPath];
	for (NSUInteger i = 0; i < values.count; i++) {
		CGFloat y = NSMinY(plot) + MIN(values[i].doubleValue / peak, 1) * plot.size.height;
		NSPoint point = NSMakePoint(NSMinX(plot) + step * i, y);
		if (i == 0) {
			[line moveToPoint:point];
		} else {
			[line lineToPoint:point];
		}
	}
	NSBezierPath *area = [line copy];
	[area lineToPoint:NSMakePoint(NSMaxX(plot), NSMinY(plot))];
	[area lineToPoint:NSMakePoint(NSMinX(plot), NSMinY(plot))];
	[area closePath];
	[[color colorWithAlphaComponent:0.2] setFill];
	[area fill];
	line.lineWidth = 1.5;
	line.lineJoinStyle = NSLineJoinStyleRound;
	[color setStroke];
	[line stroke];
}

// Series colors in order; dynamic, so they follow light and dark mode.
static NSColor *seriesColor(NSUInteger index) {
	NSArray<NSColor *> *palette = @[NSColor.systemBlueColor, NSColor.systemOrangeColor, NSColor.systemGreenColor, NSColor.systemPurpleColor];
	return palette[index % palette.count];
}

// Footer part tones from footerPart in Go: "" (grey), "green", "yellow", "orange", "red".
static NSColor *toneColor(NSString *tone) {
	if ([tone isEqualToString:@"green"]) {
		return NSColor.systemGreenColor;
	}
	if ([tone isEqualToString:@"red"]) {
		return NSColor.systemRedColor;
	}
	if ([tone isEqualToString:@"orange"]) {
		return NSColor.systemOrangeColor;
	}
	if ([tone isEqualToString:@"yellow"]) {
		return NSColor.systemYellowColor;
	}
	return NSColor.secondaryLabelColor;
}

// Draws one bar per value (0–100) across the area, each on a faint track so
// idle bars stay visible.
static void drawBars(NSArray<NSNumber *> *values, NSRect area, NSColor *color) {
	CGFloat gap = 2;
	CGFloat barWidth = (area.size.width - gap * (values.count - 1)) / values.count;
	for (NSUInteger i = 0; i < values.count; i++) {
		NSRect track = NSMakeRect(NSMinX(area) + i * (barWidth + gap), NSMinY(area), barWidth, area.size.height);
		[NSColor.quaternaryLabelColor setFill];
		[[NSBezierPath bezierPathWithRoundedRect:track xRadius:1.5 yRadius:1.5] fill];
		NSRect bar = track;
		bar.size.height = track.size.height * MAX(0, MIN(values[i].doubleValue / 100, 1));
		[color setFill];
		[[NSBezierPath bezierPathWithRoundedRect:bar xRadius:1.5 yRadius:1.5] fill];
	}
}

// Joins the footer parts with " · ", each in its tone.
static NSAttributedString *footerText(NSArray<NSDictionary *> *parts, CGFloat fontSize) {
	NSFont *font = [NSFont monospacedDigitSystemFontOfSize:fontSize weight:NSFontWeightRegular];
	NSDictionary *separatorAttributes = @{NSFontAttributeName: font, NSForegroundColorAttributeName: NSColor.secondaryLabelColor};
	NSMutableAttributedString *text = [[NSMutableAttributedString alloc] init];
	for (NSUInteger i = 0; i < parts.count; i++) {
		if (i > 0) {
			[text appendAttributedString:[[NSAttributedString alloc] initWithString:@" · " attributes:separatorAttributes]];
		}
		[text appendAttributedString:[[NSAttributedString alloc] initWithString:parts[i][@"text"]
			attributes:@{NSFontAttributeName: font, NSForegroundColorAttributeName: toneColor(parts[i][@"tone"])}]];
	}
	return text;
}

// Draws one footer line (footerLine in Go), shrunk to fit the width, and when
// fill > 0 a capacity bar of fixed width with its percentage at the right edge,
// so the disk and battery bars line up.
static void drawFooterLine(NSDictionary *line, NSRect area) {
	NSArray<NSDictionary *> *parts = arrayOrEmpty(line[@"parts"]);
	CGFloat fill = [line[@"fill"] doubleValue];
	NSString *fillLabel = line[@"fillLabel"];
	NSDictionary *labelAttributes = @{
		NSFontAttributeName: [NSFont monospacedDigitSystemFontOfSize:10 weight:NSFontWeightRegular],
		NSForegroundColorAttributeName: NSColor.secondaryLabelColor,
	};
	// The label column is as wide as "100%", so the bars stay aligned for any value.
	CGFloat labelWidth = fillLabel.length > 0 ? ceil([@"100%" sizeWithAttributes:labelAttributes].width) + 4 : 0;
	CGFloat capacityWidth = fill > 0 ? capacityBarWidth + labelWidth : 0;
	CGFloat maxTextWidth = area.size.width - (capacityWidth > 0 ? capacityWidth + 8 : 0);
	CGFloat fontSize = 10;
	NSAttributedString *text = footerText(parts, fontSize);
	if (text.size.width > maxTextWidth) {
		// Text width grows with the font size, so scale it down to fit (but stay legible).
		fontSize = MAX(7, floor(fontSize * maxTextWidth / text.size.width * 10) / 10);
		text = footerText(parts, fontSize);
	}
	NSSize textSize = text.size;
	[text drawAtPoint:NSMakePoint(NSMinX(area), NSMinY(area) + (area.size.height - textSize.height) / 2)];
	if (fill <= 0) {
		return;
	}
	NSRect track = NSMakeRect(NSMaxX(area) - capacityWidth, NSMidY(area) - 3, capacityBarWidth, 6);
	[NSColor.quaternaryLabelColor setFill];
	[[NSBezierPath bezierPathWithRoundedRect:track xRadius:3 yRadius:3] fill];
	NSRect filled = track;
	filled.size.width = track.size.width * MIN(fill, 1);
	[NSColor.secondaryLabelColor setFill];
	[[NSBezierPath bezierPathWithRoundedRect:filled xRadius:3 yRadius:3] fill];
	if (fillLabel.length > 0) {
		NSSize labelSize = [fillLabel sizeWithAttributes:labelAttributes];
		[fillLabel drawAtPoint:NSMakePoint(NSMaxX(area) - labelSize.width, NSMinY(area) + (area.size.height - labelSize.height) / 2)
			withAttributes:labelAttributes];
	}
}

static NSDictionary *graphTitleAttributes(void) {
	return @{NSFontAttributeName: [NSFont menuFontOfSize:0], NSForegroundColorAttributeName: NSColor.labelColor};
}

static NSFont *legendFont(void) {
	return [NSFont monospacedDigitSystemFontOfSize:11 weight:NSFontWeightRegular];
}

// Hidden series survive restarts in the user defaults; keys look like "Usage/RAM".
static NSString *const hiddenSeriesDefaultsKey = @"hiddenSeries";
static NSMutableSet<NSString *> *hiddenSeries;

// Lets VoiceOver hide or show a series, like a click on its legend label.
@interface LegendElement : NSAccessibilityElement
@property(weak) GraphView *graphView;
@property NSUInteger seriesIndex;
@end

// One graph block in the menu, drawn from the JSON fields of menuGraph in Go:
// a header with the title and one legend label per series, the plot, then
// optional bars and a footer. Clicking a legend label hides or shows its series.
@interface GraphView : NSView
@property(copy) NSDictionary *graph;
- (NSSize)graphSize;
- (void)toggleSeries:(NSUInteger)index;
@end

@implementation LegendElement
- (BOOL)accessibilityPerformPress {
	[self.graphView toggleSeries:self.seriesIndex];
	return YES;
}
@end

// JSON null decodes to NSNull, which would crash on count; treat it as empty.
static NSArray *arrayOrEmpty(id value) {
	return [value isKindOfClass:NSArray.class] ? value : @[];
}

@implementation GraphView

- (NSArray<NSDictionary *> *)series {
	return arrayOrEmpty(self.graph[@"series"]);
}

- (BOOL)isSeriesHidden:(NSUInteger)index {
	return [hiddenSeries containsObject:[NSString stringWithFormat:@"%@/%@", self.graph[@"title"], self.series[index][@"name"]]];
}

- (void)toggleSeries:(NSUInteger)index {
	NSString *key = [NSString stringWithFormat:@"%@/%@", self.graph[@"title"], self.series[index][@"name"]];
	if ([hiddenSeries containsObject:key]) {
		[hiddenSeries removeObject:key];
	} else {
		[hiddenSeries addObject:key];
	}
	[NSUserDefaults.standardUserDefaults setObject:hiddenSeries.allObjects forKey:hiddenSeriesDefaultsKey];
	self.needsDisplay = YES;
}

// Layout from the bottom up: footer, bars, plot, header.
- (CGFloat)footerHeight {
	return arrayOrEmpty(self.graph[@"footer"]).count * graphFooterHeight;
}

- (CGFloat)barsY {
	return 4 + (self.footerHeight > 0 ? self.footerHeight + 2 : 0);
}

// Blocks without series (battery) have no plot; the header then sits right above the footer.
- (NSRect)plotRect {
	CGFloat plotY = self.barsY + (arrayOrEmpty(self.graph[@"bars"]).count > 0 ? graphBarsHeight + 4 : 0);
	return NSMakeRect(graphInset, plotY, menuValueTab, self.series.count > 0 ? graphPlotHeight : 0);
}

- (CGFloat)titleHeight {
	return [@"Ag" sizeWithAttributes:graphTitleAttributes()].height;
}

// Blocks without a title (system line) have no header line.
- (NSSize)graphSize {
	CGFloat headerHeight = [self.graph[@"title"] length] > 0 ? self.titleHeight + 6 : 2;
	return NSMakeSize(2 * graphInset + menuValueTab, NSMaxY(self.plotRect) + headerHeight);
}

// Legend label frames in series order, laid out right to left from the plot's right edge.
- (NSArray<NSValue *> *)legendFrames {
	NSArray<NSDictionary *> *series = self.series;
	NSMutableArray<NSValue *> *frames = [NSMutableArray arrayWithCapacity:series.count];
	CGFloat headerY = NSMaxY(self.plotRect) + 3;
	CGFloat x = graphInset + menuValueTab;
	for (NSInteger i = (NSInteger)series.count - 1; i >= 0; i--) {
		NSSize size = [series[i][@"label"] sizeWithAttributes:@{NSFontAttributeName: legendFont()}];
		x -= ceil(size.width);
		NSRect frame = NSMakeRect(x, headerY + (self.titleHeight - size.height) / 2, ceil(size.width), size.height);
		[frames insertObject:[NSValue valueWithRect:frame] atIndex:0];
		x -= 10;
	}
	return frames;
}

- (void)drawRect:(NSRect)dirtyRect {
	NSArray<NSDictionary *> *series = self.series;
	NSRect plot = self.plotRect;
	if (series.count > 0) {
		[NSColor.quaternaryLabelColor setFill];
		[[NSBezierPath bezierPathWithRoundedRect:plot xRadius:4 yRadius:4] fill];
	}

	// Scale to the largest visible series, so hiding a big one zooms in on the rest.
	CGFloat peak = 0;
	NSString *peakLabel = @"";
	for (NSUInteger i = 0; i < series.count; i++) {
		if (![self isSeriesHidden:i] && [series[i][@"peak"] doubleValue] > peak) {
			peak = [series[i][@"peak"] doubleValue];
			peakLabel = series[i][@"peakLabel"];
		}
	}
	for (NSUInteger i = 0; i < series.count; i++) {
		if (![self isSeriesHidden:i]) {
			drawSeries(series[i][@"values"], peak, plot, seriesColor(i));
		}
	}
	NSDictionary *peakAttributes = @{
		NSFontAttributeName: [NSFont monospacedDigitSystemFontOfSize:9 weight:NSFontWeightRegular],
		NSForegroundColorAttributeName: NSColor.secondaryLabelColor,
	};
	CGFloat peakHeight = [peakLabel sizeWithAttributes:peakAttributes].height;
	[peakLabel drawAtPoint:NSMakePoint(NSMinX(plot) + 4, NSMaxY(plot) - peakHeight - 1) withAttributes:peakAttributes];

	NSArray<NSNumber *> *bars = arrayOrEmpty(self.graph[@"bars"]);
	if (bars.count > 0) {
		// The label ("15 cores") sits left of the bars, in the footer style.
		NSString *barsLabel = self.graph[@"barsLabel"];
		NSDictionary *labelAttributes = @{
			NSFontAttributeName: [NSFont monospacedDigitSystemFontOfSize:10 weight:NSFontWeightRegular],
			NSForegroundColorAttributeName: NSColor.secondaryLabelColor,
		};
		NSSize labelSize = [barsLabel sizeWithAttributes:labelAttributes];
		[barsLabel drawAtPoint:NSMakePoint(graphInset, self.barsY + (graphBarsHeight - labelSize.height) / 2) withAttributes:labelAttributes];
		CGFloat barsX = graphInset + (barsLabel.length > 0 ? ceil(labelSize.width) + 6 : 0);
		drawBars(bars, NSMakeRect(barsX, self.barsY, graphInset + menuValueTab - barsX, graphBarsHeight), seriesColor(0));
	}
	// Footer lines top to bottom, the last one at the bottom edge.
	NSArray<NSDictionary *> *footer = arrayOrEmpty(self.graph[@"footer"]);
	for (NSUInteger i = 0; i < footer.count; i++) {
		CGFloat lineY = 4 + (footer.count - 1 - i) * graphFooterHeight;
		drawFooterLine(footer[i], NSMakeRect(graphInset, lineY, menuValueTab, graphFooterHeight));
	}

	[self.graph[@"title"] drawAtPoint:NSMakePoint(graphInset, NSMaxY(plot) + 3) withAttributes:graphTitleAttributes()];
	// Blocks without series show their header parts where the legend would be;
	// blocks with series show them after the title, cut off before the legend.
	NSArray<NSDictionary *> *header = arrayOrEmpty(self.graph[@"header"]);
	NSArray<NSValue *> *frames = self.legendFrames;
	if (header.count > 0) {
		NSMutableAttributedString *headerText = [footerText(header, legendFont().pointSize) mutableCopy];
		NSSize headerSize = headerText.size;
		CGFloat headerY = NSMaxY(plot) + 3 + (self.titleHeight - headerSize.height) / 2;
		if (series.count == 0) {
			[headerText drawAtPoint:NSMakePoint(graphInset + menuValueTab - headerSize.width, headerY)];
		} else {
			CGFloat headerX = graphInset + ceil([self.graph[@"title"] sizeWithAttributes:graphTitleAttributes()].width) + 6;
			CGFloat headerWidth = MAX(NSMinX(frames.firstObject.rectValue) - 10 - headerX, 0);
			NSMutableParagraphStyle *truncating = [[NSMutableParagraphStyle alloc] init];
			truncating.lineBreakMode = NSLineBreakByTruncatingTail;
			[headerText addAttribute:NSParagraphStyleAttributeName value:truncating range:NSMakeRange(0, headerText.length)];
			[headerText drawInRect:NSMakeRect(headerX, headerY, headerWidth, headerSize.height)];
		}
	}
	for (NSUInteger i = 0; i < series.count; i++) {
		// Hidden series keep their label, greyed and struck through, so they can be shown again.
		NSDictionary *attributes = [self isSeriesHidden:i]
			? @{NSFontAttributeName: legendFont(), NSForegroundColorAttributeName: NSColor.tertiaryLabelColor,
				NSStrikethroughStyleAttributeName: @(NSUnderlineStyleSingle)}
			: @{NSFontAttributeName: legendFont(), NSForegroundColorAttributeName: seriesColor(i)};
		[series[i][@"label"] drawAtPoint:frames[i].rectValue.origin withAttributes:attributes];
	}
}

// Claims the click, so the menu delivers mouseUp here instead of closing.
- (void)mouseDown:(NSEvent *)event {
}

- (void)mouseUp:(NSEvent *)event {
	NSPoint point = [self convertPoint:event.locationInWindow fromView:nil];
	NSArray<NSValue *> *frames = self.legendFrames;
	for (NSUInteger i = 0; i < frames.count; i++) {
		// A little slack around the label makes small targets easier to hit.
		if (NSPointInRect(point, NSInsetRect(frames[i].rectValue, -4, -4))) {
			[self toggleSeries:i];
			return;
		}
	}
}

- (NSArray *)accessibilityChildren {
	NSArray<NSDictionary *> *series = self.series;
	NSArray<NSValue *> *frames = self.legendFrames;
	NSMutableArray<LegendElement *> *elements = [NSMutableArray arrayWithCapacity:series.count];
	for (NSUInteger i = 0; i < series.count; i++) {
		LegendElement *element = [[LegendElement alloc] init];
		element.graphView = self;
		element.seriesIndex = i;
		element.accessibilityRole = NSAccessibilityButtonRole;
		element.accessibilityLabel = [NSString stringWithFormat:@"%@, %@", series[i][@"label"], [self isSeriesHidden:i] ? @"hidden" : @"shown"];
		element.accessibilityParent = self;
		element.accessibilityFrameInParentSpace = frames[i].rectValue;
		[elements addObject:element];
	}
	return elements;
}

@end

// Blocks forever; must run on the main thread because AppKit requires it.
static void runStatusBar(void) {
	@autoreleasepool {
		[NSApplication sharedApplication];
		// Accessory: no Dock icon, no app menu.
		[NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];

		statusItem = [[NSStatusBar systemStatusBar] statusItemWithLength:NSVariableStatusItemLength];
		showStatus(@{@"llm": @[@{@"label": @"LLM", @"value": @"–", @"reserve": @[@"idle"]}]});

		menu = [[NSMenu alloc] init];
		// Disabled items are always drawn grey, so items without an action stay enabled.
		menu.autoenablesItems = NO;
		menuDelegate = [[MenuDelegate alloc] init];
		menu.delegate = menuDelegate;
		hiddenSeries = [NSMutableSet setWithArray:[NSUserDefaults.standardUserDefaults stringArrayForKey:hiddenSeriesDefaultsKey] ?: @[]];
		for (int i = 0; i < graphCount; i++) {
			// Sized on the first update, when the graph image exists.
			graphViews[i] = [[GraphView alloc] initWithFrame:NSZeroRect];
			NSMenuItem *item = [[NSMenuItem alloc] init];
			item.view = graphViews[i];
			[menu addItem:item];
		}
		[menu addItem:[NSMenuItem separatorItem]];
		NSMenuItem *quit = [menu addItemWithTitle:@"Quit" action:@selector(terminate:) keyEquivalent:@"q"];
		quit.target = NSApp;
		statusItem.menu = menu;

		[NSApp run];
	}
}

// Safe to call from any thread: decodes the bar JSON (statusBarTexts in Go),
// then updates on the main thread.
// Go's threads have no autorelease pool, so without one here every decoded
// JSON object would stay in memory until the app quits.
static void setStatus(const char *barJSON) {
	@autoreleasepool {
		NSError *error = nil;
		NSDictionary *bar = [NSJSONSerialization JSONObjectWithData:[NSData dataWithBytes:barJSON length:strlen(barJSON)] options:0 error:&error];
		if (![bar isKindOfClass:NSDictionary.class]) {
			NSLog(@"decode menu bar: %@", error);
			return;
		}
		dispatch_async(dispatch_get_main_queue(), ^{
			updateStatus(bar);
		});
	}
}

// Safe to call from any thread: decodes the graph JSON, then redraws on the main thread.
static void setGraph(int index, const char *json) {
	@autoreleasepool {
		if (index < 0 || index >= graphCount) {
			return;
		}
		NSError *error = nil;
		NSDictionary *graph = [NSJSONSerialization JSONObjectWithData:[NSData dataWithBytes:json length:strlen(json)] options:0 error:&error];
		if (![graph isKindOfClass:NSDictionary.class]) {
			NSLog(@"decode graph %d: %@", index, error);
			return;
		}
		dispatch_async(dispatch_get_main_queue(), ^{
			GraphView *view = graphViews[index];
			view.graph = graph;
			[view setFrameSize:view.graphSize];
			view.needsDisplay = YES;
			// A block with nothing to show (e.g. "Power" on a Mac without battery and energy modes) is hidden.
			view.enclosingMenuItem.hidden = arrayOrEmpty(graph[@"series"]).count == 0 && arrayOrEmpty(graph[@"footer"]).count == 0
				&& arrayOrEmpty(graph[@"header"]).count == 0;
			NSMutableArray<NSString *> *parts = [NSMutableArray array];
			for (NSDictionary *series in arrayOrEmpty(graph[@"series"])) {
				[parts addObject:series[@"label"]];
			}
			for (NSDictionary *part in arrayOrEmpty(graph[@"header"])) {
				[parts addObject:part[@"text"]];
			}
			for (NSDictionary *line in arrayOrEmpty(graph[@"footer"])) {
				for (NSDictionary *part in arrayOrEmpty(line[@"parts"])) {
					[parts addObject:part[@"text"]];
				}
			}
			NSString *title = graph[@"title"];
			NSString *text = [parts componentsJoinedByString:@", "];
			view.accessibilityLabel = title.length > 0 ? [NSString stringWithFormat:@"%@: %@", title, text] : text;
		});
	}
}
*/
import "C"

import (
	"encoding/json"
	"fmt"
	"runtime"
	"unsafe"

	"github.com/toniarndt/llm-status/internal/errlog"
)

func init() {
	// Keep main on the main OS thread so AppKit runs there.
	runtime.LockOSThread()
}

func runStatusBar() {
	C.runStatusBar()
}

// statusErrors keeps a failing menu bar update from writing the same error every second.
var statusErrors errlog.Logger

func setStatus(bar statusBarTexts) {
	data, err := json.Marshal(bar)
	statusErrors.Report(err)
	if err != nil {
		return
	}
	barJSON := C.CString(string(data))
	defer C.free(unsafe.Pointer(barJSON))
	C.setStatus(barJSON)
}

// Graph slots in the menu, top to bottom; graphCount in C must match.
const (
	llmGraphIndex     = 0
	versionGraphIndex = 1
)

// graphErrors keeps a failing graph from writing the same error every second.
var graphErrors [versionGraphIndex + 1]errlog.Logger

func setGraph(index int, graph menuGraph) {
	data, err := json.Marshal(graph)
	if err != nil {
		err = fmt.Errorf("encode graph %d: %w", index, err)
	}
	graphErrors[index].Report(err)
	if err != nil {
		return
	}
	text := C.CString(string(data))
	defer C.free(unsafe.Pointer(text))
	C.setGraph(C.int(index), text)
}

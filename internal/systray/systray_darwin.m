/*
  macOS AppKit backend for the zen-forge menu-bar icon.

  Derived from the systray project (https://github.com/getlantern/systray),
  licensed under the Apache License. See COPYING.md in the project root.

  Design notes (zen-forge):
  - Unlike getlantern upstream, this file never calls [NSApp run] and never
    sets the NSApplication delegate. Wails owns both; replacing them breaks the
    main window. We only add an NSStatusItem and its NSMenu.
  - We register an observer for NSApplicationDidHideNotification. Wails calls
    [NSApp hide:nil] when the user closes the window (HideWindowOnClose), so
    this is the hook that lets us drop the Dock icon by switching to the
    Accessory activation policy. Clicking "Open" switches back to Regular and
    reactivates the app before the Go side shows the window.
*/

#import <Cocoa/Cocoa.h>
#import <dispatch/dispatch.h>
#include <stdlib.h>
#include "systray.h"

#if __MAC_OS_X_VERSION_MIN_REQUIRED < 101400
  #ifndef NSControlStateValueOff
    #define NSControlStateValueOff NSOffState
  #endif
  #ifndef NSControlStateValueOn
    #define NSControlStateValueOn NSOnState
  #endif
#endif

@interface ZFMenuItem : NSObject
{
  @public
    NSNumber* menuId;
    NSNumber* parentMenuId;
    NSString* title;
    NSString* tooltip;
    short disabled;
    short checked;
}
- (id)initWithId:(int)theMenuId
  withParentMenuId:(int)theParentMenuId
         withTitle:(const char*)theTitle
       withTooltip:(const char*)theTooltip
      withDisabled:(short)theDisabled
       withChecked:(short)theChecked;
@end

@implementation ZFMenuItem
- (id)initWithId:(int)theMenuId
  withParentMenuId:(int)theParentMenuId
         withTitle:(const char*)theTitle
       withTooltip:(const char*)theTooltip
      withDisabled:(short)theDisabled
       withChecked:(short)theChecked
{
  menuId = [NSNumber numberWithInt:theMenuId];
  parentMenuId = [NSNumber numberWithInt:theParentMenuId];
  title = [[NSString alloc] initWithCString:theTitle encoding:NSUTF8StringEncoding];
  tooltip = [[NSString alloc] initWithCString:theTooltip encoding:NSUTF8StringEncoding];
  disabled = theDisabled;
  checked = theChecked;
  return self;
}
@end

@interface ZFSystrayDelegate : NSObject <NSApplicationDelegate>
- (void)add_or_update_menu_item:(ZFMenuItem*)item;
- (void)add_separator:(NSNumber*)menuId;
- (void)hide_menu_item:(NSNumber*)menuId;
- (void)show_menu_item:(NSNumber*)menuId;
- (void)setMenuItemIcon:(NSArray*)imageAndMenuId;
- (void)setIcon:(NSImage*)image;
- (void)setTitle:(NSString*)title;
- (void)setTooltip:(NSString*)tooltip;
- (void)setRemovalAllowed:(NSNumber*)allowed;
- (IBAction)menuHandler:(id)sender;
- (void)handleAppHide:(NSNotification*)note;
- (void)quitTray;
@end

@implementation ZFSystrayDelegate
{
  NSStatusItem* statusItem;
  NSMenu* menu;
}

- (id)init
{
  self = [super init];
  if (self) {
    statusItem = [[NSStatusBar systemStatusBar] statusItemWithLength:NSVariableStatusItemLength];
    menu = [[NSMenu alloc] init];
    [menu setAutoenablesItems:NO];
    [statusItem setMenu:menu];
    statusItem.visible = TRUE;

    // Wails posts NSApplicationDidHideNotification on HideWindowOnClose.
    // Drop the Dock icon from that point on; the menu-bar item remains.
    [[NSNotificationCenter defaultCenter] addObserver:self
                                             selector:@selector(handleAppHide:)
                                                 name:NSApplicationDidHideNotification
                                               object:nil];
    // The status item exists now, so it is safe for Go to build the menu.
    systray_ready();
  }
  return self;
}

- (void)handleAppHide:(NSNotification*)note
{
  // Accessory removes the Dock icon and main menu, leaving only the status item.
  [NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
}

- (void)setIcon:(NSImage*)image
{
  statusItem.button.image = image;
  [self updateTitleButtonStyle];
}

- (void)setTitle:(NSString*)title
{
  statusItem.button.title = title;
  [self updateTitleButtonStyle];
}

- (void)updateTitleButtonStyle
{
  if (statusItem.button.image != nil) {
    statusItem.button.imagePosition = ([statusItem.button.title length] == 0) ? NSImageOnly : NSImageLeft;
  } else {
    statusItem.button.imagePosition = NSNoImage;
  }
}

- (void)setTooltip:(NSString*)tooltip
{
  statusItem.button.toolTip = tooltip;
}

- (void)setRemovalAllowed:(NSNumber*)allowed
{
  if ([statusItem respondsToSelector:@selector(setBehavior:)]) {
    NSStatusItemBehavior behavior = [statusItem behavior];
    if ([allowed boolValue]) {
      behavior |= NSStatusItemBehaviorRemovalAllowed;
    } else {
      behavior &= ~NSStatusItemBehaviorRemovalAllowed;
    }
    [statusItem setBehavior:behavior];
  }
}

- (IBAction)menuHandler:(id)sender
{
  NSNumber* menuId = [sender representedObject];
  systray_menu_item_selected(menuId.intValue);
}

static NSMenuItem* find_menu_item(NSMenu* ourMenu, NSNumber* menuId)
{
  NSMenuItem* found = [ourMenu itemWithTag:[menuId integerValue]];
  if (found != NULL) return found;
  for (NSMenuItem* item in [ourMenu itemArray]) {
    if (item.hasSubmenu) {
      found = find_menu_item(item.submenu, menuId);
      if (found != NULL) return found;
    }
  }
  return NULL;
}

- (void)add_or_update_menu_item:(ZFMenuItem*)item
{
  NSMenu* theMenu = menu;
  if ([item->parentMenuId integerValue] > 0) {
    NSMenuItem* parent = find_menu_item(menu, item->parentMenuId);
    if (parent != NULL) {
      if (parent.hasSubmenu) {
        theMenu = parent.submenu;
      } else {
        NSMenu* sub = [[NSMenu alloc] init];
        [sub setAutoenablesItems:NO];
        [parent setSubmenu:sub];
        theMenu = sub;
      }
    }
  }

  NSMenuItem* menuItem = find_menu_item(theMenu, item->menuId);
  if (menuItem == NULL) {
    menuItem = [theMenu addItemWithTitle:item->title
                                  action:@selector(menuHandler:)
                           keyEquivalent:@""];
    [menuItem setRepresentedObject:item->menuId];
  }
  [menuItem setTitle:item->title];
  [menuItem setTag:[item->menuId integerValue]];
  [menuItem setTarget:self];
  [menuItem setToolTip:item->tooltip];
  menuItem.enabled = !(item->disabled == 1);
  menuItem.state = (item->checked == 1) ? NSControlStateValueOn : NSControlStateValueOff;
}

- (void)add_separator:(NSNumber*)menuId
{
  [menu addItem:[NSMenuItem separatorItem]];
}

- (void)hide_menu_item:(NSNumber*)menuId
{
  NSMenuItem* item = find_menu_item(menu, menuId);
  if (item != NULL) [item setHidden:TRUE];
}

- (void)show_menu_item:(NSNumber*)menuId
{
  NSMenuItem* item = find_menu_item(menu, menuId);
  if (item != NULL) [item setHidden:FALSE];
}

- (void)setMenuItemIcon:(NSArray*)imageAndMenuId
{
  NSImage* image = [imageAndMenuId objectAtIndex:0];
  NSNumber* menuId = [imageAndMenuId objectAtIndex:1];
  NSMenuItem* item = find_menu_item(menu, menuId);
  if (item != NULL) item.image = image;
}

- (void)quitTray
{
  [statusItem setMenu:nil];
  [[NSStatusBar systemStatusBar] removeStatusItem:statusItem];
  statusItem = nil;
}

@end

// Single shared delegate instance (we intentionally do NOT install it as
// NSApp's delegate - Wails owns that slot). AppKit requires all UI objects,
// especially NSStatusItem/NSWindow, to be created on the main thread.
static ZFSystrayDelegate* trayDelegate = nil;
static dispatch_once_t trayOnce;

static ZFSystrayDelegate* sharedTray()
{
  if ([NSThread isMainThread]) {
    dispatch_once(&trayOnce, ^{
      trayDelegate = [[ZFSystrayDelegate alloc] init];
    });
    return trayDelegate;
  }

  // A Go goroutine may need to update the menu before the deferred creation
  // block has run. Force creation onto the main queue instead of racing it.
  __block ZFSystrayDelegate* delegate = nil;
  dispatch_sync(dispatch_get_main_queue(), ^{
    delegate = sharedTray();
  });
  return delegate;
}

static void runOnMainThread(SEL method, id object)
{
  // The delegate is NOT NSApp's delegate, so sending these selectors to
  // NSApplication would raise "unrecognized selector" after startup.
  ZFSystrayDelegate* delegate = sharedTray();
  [delegate performSelectorOnMainThread:method
                            withObject:object
                         waitUntilDone:NO];
}

void registerSystrayOnMainThread(void)
{
  if ([NSThread isMainThread]) {
    // Creating the delegate builds the status item and fires systray_ready().
    (void)sharedTray();
    return;
  }

  dispatch_async(dispatch_get_main_queue(), ^{
    (void)sharedTray();
  });
}

void registerSystray(void)
{
  registerSystrayOnMainThread();
}

int nativeLoop(void)
{
  // No-op: Wails drives the NSApplication event loop.
  return EXIT_SUCCESS;
}

void setIcon(const char* iconBytes, int length, bool template)
{
  NSData* buffer = [NSData dataWithBytes:iconBytes length:length];
  NSImage* image = [[NSImage alloc] initWithData:buffer];
  [image setSize:NSMakeSize(18, 18)];
  image.template = template;
  runOnMainThread(@selector(setIcon:), (id)image);
}

void setMenuItemIcon(const char* iconBytes, int length, int menuId, bool template)
{
  NSData* buffer = [NSData dataWithBytes:iconBytes length:length];
  NSImage* image = [[NSImage alloc] initWithData:buffer];
  [image setSize:NSMakeSize(16, 16)];
  image.template = template;
  NSNumber* mId = [NSNumber numberWithInt:menuId];
  runOnMainThread(@selector(setMenuItemIcon:), @[image, (id)mId]);
}

void setTitle(char* ctitle)
{
  NSString* title = [[NSString alloc] initWithCString:ctitle encoding:NSUTF8StringEncoding];
  free(ctitle);
  runOnMainThread(@selector(setTitle:), (id)title);
}

void setTooltip(char* ctooltip)
{
  NSString* tooltip = [[NSString alloc] initWithCString:ctooltip encoding:NSUTF8StringEncoding];
  free(ctooltip);
  runOnMainThread(@selector(setTooltip:), (id)tooltip);
}

void setRemovalAllowed(bool allowed)
{
  runOnMainThread(@selector(setRemovalAllowed:), (id)[NSNumber numberWithBool:allowed]);
}

void add_or_update_menu_item(int menuId, int parentMenuId, char* title, char* tooltip, short disabled, short checked, short isCheckable)
{
  ZFMenuItem* item = [[ZFMenuItem alloc] initWithId:menuId
                               withParentMenuId:parentMenuId
                                      withTitle:title
                                    withTooltip:tooltip
                                   withDisabled:disabled
                                    withChecked:checked];
  free(title);
  free(tooltip);
  runOnMainThread(@selector(add_or_update_menu_item:), (id)item);
}

void add_separator(int menuId)
{
  runOnMainThread(@selector(add_separator:), (id)[NSNumber numberWithInt:menuId]);
}

void hide_menu_item(int menuId)
{
  runOnMainThread(@selector(hide_menu_item:), (id)[NSNumber numberWithInt:menuId]);
}

void show_menu_item(int menuId)
{
  runOnMainThread(@selector(show_menu_item:), (id)[NSNumber numberWithInt:menuId]);
}

void setActivationPolicyAccessory(bool accessory)
{
  dispatch_block_t changePolicy = ^{
    if (accessory) {
      [NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
    } else {
      [NSApp setActivationPolicy:NSApplicationActivationPolicyRegular];
      [NSApp activateIgnoringOtherApps:YES];
    }
  };

  // openWindow() calls this from a menu-handler goroutine, but AppKit calls
  // must stay on the main thread. Use dispatch_sync because showing the Wails
  // window must happen only after Regular policy has been restored.
  if ([NSThread isMainThread]) {
    changePolicy();
  } else {
    dispatch_sync(dispatch_get_main_queue(), changePolicy);
  }
}

void quit(void)
{
  runOnMainThread(@selector(quitTray), nil);
}

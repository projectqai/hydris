// Serial port discovery (IOKit) and I/O (POSIX) for macOS.

#import <Foundation/Foundation.h>
#import <IOKit/IOKitLib.h>
#import <IOKit/serial/IOSerialKeys.h>
#import <IOKit/usb/IOUSBLib.h>
#import <sys/ioctl.h>
#import <termios.h>
#import <poll.h>
#import "hal.h"

// ---------------------------------------------------------------------------
// Error handling (shared with hal_ble.m)
// ---------------------------------------------------------------------------

static NSLock *_errorLock;
static NSString *_lastError;

__attribute__((constructor))
static void hal_init_error(void) {
    _errorLock = [[NSLock alloc] init];
}

void hal_set_error(NSString *msg) {
    [_errorLock lock];
    _lastError = [msg copy];
    [_errorLock unlock];
}

int32_t HalGetError(uint8_t *buf, int32_t n) {
    [_errorLock lock];
    NSString *err = _lastError;
    _lastError = nil;
    [_errorLock unlock];

    if (!err) return 0;
    NSData *utf8 = [err dataUsingEncoding:NSUTF8StringEncoding];
    int32_t count = (int32_t)MIN(utf8.length, (NSUInteger)n);
    memcpy(buf, utf8.bytes, count);
    return count;
}

// ---------------------------------------------------------------------------
// Handle maps
// ---------------------------------------------------------------------------

// A port's fd stays open while a read or write uses it, so a close cannot give
// its number to the next port opened in the middle of that call.
@interface HalSerialPort : NSObject
@property int fd;
@property int users;
@property BOOL closed;
@end
@implementation HalSerialPort
@end

static NSLock *_serialLock;
static NSMutableDictionary<NSNumber *, HalSerialPort *> *_serialPorts;  // handle -> port
static int64_t _serialNextHandle = 1;

NSLock *_watchLock;
NSMutableDictionary<NSNumber *, id> *_watches;  // handle -> watcher block/object
int64_t _watchNextHandle = 1;

__attribute__((constructor))
static void hal_init_serial(void) {
    _serialLock = [[NSLock alloc] init];
    _serialPorts = [NSMutableDictionary new];
    _watchLock = [[NSLock alloc] init];
    _watches = [NSMutableDictionary new];
}

// ---------------------------------------------------------------------------
// Serial discovery via IOKit
// ---------------------------------------------------------------------------

static NSData *scanSerialPortsJSON(void) {
    NSMutableArray *ports = [NSMutableArray new];

    io_iterator_t iter = 0;
    CFMutableDictionaryRef matching = IOServiceMatching(kIOSerialBSDServiceValue);
    if (IOServiceGetMatchingServices(kIOMainPortDefault, matching, &iter) != KERN_SUCCESS)
        return [NSJSONSerialization dataWithJSONObject:ports options:0 error:nil];

    io_object_t service;
    while ((service = IOIteratorNext(iter)) != 0) {
        CFTypeRef pathCF = IORegistryEntryCreateCFProperty(service, CFSTR(kIOCalloutDeviceKey), kCFAllocatorDefault, 0);
        if (!pathCF) { IOObjectRelease(service); continue; }

        NSString *path = (__bridge_transfer NSString *)pathCF;
        if (![path hasPrefix:@"/dev/cu."]) { IOObjectRelease(service); continue; }

        NSMutableDictionary *info = [NSMutableDictionary new];
        info[@"Path"] = path;
        info[@"StablePath"] = path;
        info[@"Name"] = [path lastPathComponent];
        info[@"Key"] = @"";
        info[@"VendorID"] = @0;
        info[@"ProductID"] = @0;
        info[@"SerialNumber"] = @"";
        info[@"ManufacturerName"] = @"";
        info[@"ProductName"] = @"";

        // Walk up IOKit tree to find USB properties
        io_object_t parent = service;
        IOObjectRetain(parent);
        for (int i = 0; i < 8; i++) {
            CFTypeRef vid = IORegistryEntryCreateCFProperty(parent, CFSTR("idVendor"), kCFAllocatorDefault, 0);
            if (vid) {
                info[@"VendorID"] = (__bridge_transfer NSNumber *)vid;

                CFTypeRef pid = IORegistryEntryCreateCFProperty(parent, CFSTR("idProduct"), kCFAllocatorDefault, 0);
                if (pid) info[@"ProductID"] = (__bridge_transfer NSNumber *)pid;

                CFTypeRef sn = IORegistryEntryCreateCFProperty(parent, CFSTR("USB Serial Number"), kCFAllocatorDefault, 0);
                if (sn) info[@"SerialNumber"] = (__bridge_transfer NSString *)sn;

                CFTypeRef mfr = IORegistryEntryCreateCFProperty(parent, CFSTR("USB Vendor Name"), kCFAllocatorDefault, 0);
                if (mfr) info[@"ManufacturerName"] = (__bridge_transfer NSString *)mfr;

                CFTypeRef prod = IORegistryEntryCreateCFProperty(parent, CFSTR("USB Product Name"), kCFAllocatorDefault, 0);
                if (prod) {
                    info[@"ProductName"] = (__bridge_transfer NSString *)prod;
                    info[@"Name"] = info[@"ProductName"];
                }

                NSString *sn2 = info[@"SerialNumber"];
                if (sn2.length > 0) {
                    info[@"Key"] = [NSString stringWithFormat:@"%@:%@:%@",
                                    info[@"VendorID"], info[@"ProductID"], sn2];
                }
                IOObjectRelease(parent);
                goto done;
            }
            io_object_t next = 0;
            if (IORegistryEntryGetParentEntry(parent, kIOServicePlane, &next) != KERN_SUCCESS) {
                IOObjectRelease(parent);
                break;
            }
            IOObjectRelease(parent);
            parent = next;
        }
done:
        [ports addObject:info];
        IOObjectRelease(service);
    }
    IOObjectRelease(iter);

    return [NSJSONSerialization dataWithJSONObject:ports options:0 error:nil];
}

// Watcher state
@interface HalSerialWatcher : NSObject {
    HalDataCallback _cb;
    IONotificationPortRef _notifyPort;
    dispatch_queue_t _queue;
    io_iterator_t _addIter;
    io_iterator_t _removeIter;
    BOOL _stopped;
}
@end

@implementation HalSerialWatcher

- (instancetype)initWithCallback:(HalDataCallback)cb {
    self = [super init];
    _cb = cb;
    _stopped = NO;

    _notifyPort = IONotificationPortCreate(kIOMainPortDefault);
    if (!_notifyPort) return self;

    _queue = dispatch_queue_create("hydris.serial.watch", DISPATCH_QUEUE_SERIAL);
    IONotificationPortSetDispatchQueue(_notifyPort, _queue);

    // Add notification
    CFMutableDictionaryRef addMatch = IOServiceMatching(kIOSerialBSDServiceValue);
    CFRetain(addMatch);  // IOServiceAddMatchingNotification consumes one
    IOServiceAddMatchingNotification(_notifyPort, kIOFirstMatchNotification, addMatch,
        hal_serial_notify, (__bridge void *)self, &_addIter);
    while (IOIteratorNext(_addIter)) {}  // drain

    // Remove notification
    CFMutableDictionaryRef removeMatch = IOServiceMatching(kIOSerialBSDServiceValue);
    CFRetain(removeMatch);
    IOServiceAddMatchingNotification(_notifyPort, kIOTerminatedNotification, removeMatch,
        hal_serial_notify, (__bridge void *)self, &_removeIter);
    while (IOIteratorNext(_removeIter)) {}  // drain

    dispatch_sync(_queue, ^{ [self sendSnapshot]; });
    return self;
}

- (void)sendSnapshot {
    if (_stopped) return;
    NSData *json = scanSerialPortsJSON();
    if (json) _cb((const uint8_t *)json.bytes, (int32_t)json.length);
}

// On the queue the notifications run on, so none is running or runs after stop returns.
- (void)stop {
    void (^teardown)(void) = ^{
        self->_stopped = YES;
        if (self->_addIter) { IOObjectRelease(self->_addIter); self->_addIter = 0; }
        if (self->_removeIter) { IOObjectRelease(self->_removeIter); self->_removeIter = 0; }
        if (self->_notifyPort) { IONotificationPortDestroy(self->_notifyPort); self->_notifyPort = nil; }
    };
    if (_queue) dispatch_sync(_queue, teardown); else teardown();
}

static void hal_serial_notify(void *refcon, io_iterator_t iterator) {
    while (IOIteratorNext(iterator)) {}  // drain
    HalSerialWatcher *w = (__bridge HalSerialWatcher *)refcon;
    [w sendSnapshot];
}

@end

// ---------------------------------------------------------------------------
// Exported C functions — Serial
// ---------------------------------------------------------------------------

uintptr_t HalSerialWatch(HalDataCallback cb) {
    HalSerialWatcher *w = [[HalSerialWatcher alloc] initWithCallback:cb];
    [_watchLock lock];
    int64_t handle = _watchNextHandle++;
    _watches[@(handle)] = w;
    [_watchLock unlock];
    return (uintptr_t)handle;
}

void HalStopWatch(uintptr_t handle) {
    [_watchLock lock];
    id obj = _watches[@((int64_t)handle)];
    [_watches removeObjectForKey:@((int64_t)handle)];
    [_watchLock unlock];

    if ([obj isKindOfClass:[HalSerialWatcher class]])
        [(HalSerialWatcher *)obj stop];
    // BLE watcher stop is a block — see hal_ble.m
    if ([obj isKindOfClass:NSClassFromString(@"NSBlock")])
        ((void(^)(void))obj)();
}

static speed_t baud_to_speed(int32_t baud) {
    switch (baud) {
        case 300:    return B300;
        case 1200:   return B1200;
        case 2400:   return B2400;
        case 4800:   return B4800;
        case 9600:   return B9600;
        case 19200:  return B19200;
        case 38400:  return B38400;
        case 57600:  return B57600;
        case 115200: return B115200;
        case 230400: return B230400;
        default:     return 0;
    }
}

int64_t HalSerialOpen(const char *path, int32_t baud) {
    int fd = open(path, O_RDWR | O_NOCTTY | O_NONBLOCK);
    if (fd < 0) {
        hal_set_error([NSString stringWithFormat:@"%s", strerror(errno)]);
        return 0;
    }

    struct termios opts;
    tcgetattr(fd, &opts);
    cfmakeraw(&opts);

    speed_t speed = baud_to_speed(baud);
    if (speed) {
        cfsetispeed(&opts, speed);
        cfsetospeed(&opts, speed);
    }

    // A read after poll must not block, or a close would wait on it.
    opts.c_cc[VMIN] = 0;
    opts.c_cc[VTIME] = 0;
    tcsetattr(fd, TCSANOW, &opts);

    // Non-standard baud rates via IOSSIOSPEED
    if (!speed) {
        unsigned long rate = (unsigned long)baud;
        if (ioctl(fd, _IOW('T', 2, speed_t), &rate) != 0) {
            hal_set_error([NSString stringWithFormat:@"IOSSIOSPEED: %s", strerror(errno)]);
            close(fd);
            return 0;
        }
    }

    // Clear non-blocking
    int flags = fcntl(fd, F_GETFL);
    fcntl(fd, F_SETFL, flags & ~O_NONBLOCK);

    HalSerialPort *port = [HalSerialPort new];
    port.fd = fd;
    [_serialLock lock];
    int64_t handle = _serialNextHandle++;
    _serialPorts[@(handle)] = port;
    [_serialLock unlock];

    return handle;
}

static HalSerialPort *serial_acquire(int64_t handle) {
    [_serialLock lock];
    HalSerialPort *port = _serialPorts[@(handle)];
    if (port) port.users++;
    [_serialLock unlock];
    if (!port) hal_set_error(@"unknown serial handle");
    return port;
}

static void serial_release(HalSerialPort *port) {
    [_serialLock lock];
    BOOL last = --port.users == 0 && port.closed;
    [_serialLock unlock];
    if (last) close(port.fd);
}

static BOOL serial_closed(HalSerialPort *port) {
    [_serialLock lock];
    BOOL closed = port.closed;
    [_serialLock unlock];
    return closed;
}

// A read blocked on a tty is not woken by close(), so it waits in slices and
// returns 0 bytes after each, letting a closed handle end the reader.
int32_t HalSerialRead(int64_t handle, uint8_t *buf, int32_t n) {
    HalSerialPort *port = serial_acquire(handle);
    if (!port) return -1;

    int32_t result = -1;
    struct pollfd p = { .fd = port.fd, .events = POLLIN };
    int ready = poll(&p, 1, 200);
    if (serial_closed(port)) {
        hal_set_error(@"serial port closed");
    } else if (ready < 0) {
        if (errno == EINTR) result = 0;
        else hal_set_error([NSString stringWithFormat:@"%s", strerror(errno)]);
    } else if (ready == 0) {
        result = 0;
    } else if (p.revents & (POLLNVAL | POLLERR | POLLHUP)) {
        hal_set_error(@"serial port closed");
    } else {
        ssize_t r = read(port.fd, buf, n);
        if (r < 0) hal_set_error([NSString stringWithFormat:@"%s", strerror(errno)]);
        else result = (int32_t)r;
    }
    serial_release(port);
    return result;
}

int32_t HalSerialWrite(int64_t handle, const uint8_t *buf, int32_t n) {
    HalSerialPort *port = serial_acquire(handle);
    if (!port) return -1;

    ssize_t w = write(port.fd, buf, n);
    if (w < 0) hal_set_error([NSString stringWithFormat:@"%s", strerror(errno)]);
    serial_release(port);
    return w < 0 ? -1 : (int32_t)w;
}

// The fd closes now, or when the last read or write on it returns.
int32_t HalSerialClose(int64_t handle) {
    [_serialLock lock];
    HalSerialPort *port = _serialPorts[@(handle)];
    [_serialPorts removeObjectForKey:@(handle)];
    port.closed = YES;
    BOOL idle = port.users == 0;
    [_serialLock unlock];
    if (!port) { hal_set_error(@"unknown serial handle"); return -1; }

    if (idle) close(port.fd);
    return 0;
}

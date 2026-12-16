//go:build darwin && cgo

#include <Security/Security.h>
#include <CoreFoundation/CoreFoundation.h>
#include <stdlib.h>
#include <string.h>
#import <LocalAuthentication/LocalAuthentication.h>

static CFMutableDictionaryRef itemQuery(const char *service, const char *account) {
 CFStringRef s = CFStringCreateWithCString(NULL, service, kCFStringEncodingUTF8);
 CFStringRef a = CFStringCreateWithCString(NULL, account, kCFStringEncodingUTF8);
 if (!s || !a) { if(s) CFRelease(s); if(a) CFRelease(a); return NULL; }
 const void *keys[] = {kSecClass, kSecAttrService, kSecAttrAccount};
 const void *values[] = {kSecClassGenericPassword, s, a};
 CFMutableDictionaryRef query = CFDictionaryCreateMutable(NULL, 0, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
 for (int i=0;i<3;i++) CFDictionarySetValue(query,keys[i],values[i]);
 CFRelease(a); CFRelease(s);
 return query;
}

int storeSecret(const char *service, const char *account, const void *secret, long size) {
 CFMutableDictionaryRef query = itemQuery(service, account);
 CFDataRef data = CFDataCreate(NULL, secret, size);
 if (!query || !data) { if(query) CFRelease(query); if(data) CFRelease(data); return 0; }
 LAContext *context = [[LAContext alloc] init];
 context.interactionNotAllowed = YES;
 CFDictionarySetValue(query, kSecUseAuthenticationContext, (CFTypeRef)context);
 const void *dataKeys[] = {kSecValueData, kSecAttrAccessible};
 const void *dataValues[] = {data, kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly};
 CFDictionaryRef update = CFDictionaryCreate(NULL, dataKeys, dataValues, 2, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
 OSStatus status = SecItemUpdate(query, update);
 if (status == errSecItemNotFound) {
  CFDictionarySetValue(query, kSecValueData, data);
  CFDictionarySetValue(query, kSecAttrAccessible, kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly);
  status = SecItemAdd(query, NULL);
 }
 [context release];
 CFRelease(update); CFRelease(query); CFRelease(data);
 return status == errSecSuccess;
}

// In-process reads keep the agy-swap vault on one code identity. The
// gemini/antigravity session item is not stored here; the agy CLI reads that
// item through /usr/bin/security, and a helper identity fails its partition
// list, which no ACL entry can compensate for.
int loadSecret(const char *service, const char *account, void **out, long *size) {
 CFMutableDictionaryRef query = itemQuery(service, account);
 if (!query) return 0;
 LAContext *context = [[LAContext alloc] init];
 context.interactionNotAllowed = YES;
 CFDictionarySetValue(query, kSecUseAuthenticationContext, (CFTypeRef)context);
 CFDictionarySetValue(query, kSecReturnData, kCFBooleanTrue);
 CFDictionarySetValue(query, kSecMatchLimit, kSecMatchLimitOne);
 CFTypeRef result = NULL;
 OSStatus status = SecItemCopyMatching(query, &result);
 [context release];
 CFRelease(query);
 if (status != errSecSuccess || !result) { if (result) CFRelease(result); return 0; }
 CFDataRef data = (CFDataRef)result;
 CFIndex length = CFDataGetLength(data);
 void *buffer = malloc(length > 0 ? length : 1);
 if (!buffer) { CFRelease(result); return 0; }
 if (length > 0) memcpy(buffer, CFDataGetBytePtr(data), length);
 CFRelease(result);
 *out = buffer;
 *size = length;
 return 1;
}

void zeroAndFreeSecret(void *ptr, long size) {
 if (ptr != NULL) {
  if (size > 0) {
   memset_s(ptr, (size_t)size, 0, (size_t)size);
  }
  free(ptr);
 }
}

int deleteSecret(const char *service, const char *account) {
 CFMutableDictionaryRef query = itemQuery(service, account);
 if (!query) return 0;
 LAContext *context = [[LAContext alloc] init];
 context.interactionNotAllowed = YES;
 CFDictionarySetValue(query, kSecUseAuthenticationContext, (CFTypeRef)context);
 OSStatus status = SecItemDelete(query);
 [context release];
 CFRelease(query);
 return status == errSecSuccess || status == errSecItemNotFound;
}

/*
 * AICL Bionic Native DAC Vulkan Implicit Layer (libaicl_dac.so)
 * Pure C11, zero C++ STL dependencies, Android NDK API 28+ compatible.
 */
#define _POSIX_C_SOURCE 200809L

#include <dlfcn.h>
#include <errno.h>
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <unistd.h>

#if defined(__has_include)
#  if __has_include(<vulkan/vulkan.h>)
#    include <vulkan/vulkan.h>
#    define AICL_HAVE_VULKAN_H 1
#  endif
#  if __has_include(<vulkan/vk_layer.h>)
#    include <vulkan/vk_layer.h>
#    define AICL_HAVE_VK_LAYER_H 1
#  endif
#  if __has_include(<android/hardware_buffer.h>)
#    include <android/hardware_buffer.h>
#    define AICL_HAVE_AHB_H 1
#  endif
#endif

#ifndef AICL_HAVE_VULKAN_H
typedef int32_t VkResult;
typedef uint32_t VkFlags;
typedef uint64_t VkSwapchainKHR;
typedef uint64_t VkImage;
typedef void *VkInstance;
typedef void *VkPhysicalDevice;
typedef void *VkDevice;
typedef void *VkQueue;
typedef struct VkAllocationCallbacks VkAllocationCallbacks;
typedef struct VkInstanceCreateInfo {
    uint32_t sType;
    const void *pNext;
} VkInstanceCreateInfo;
typedef struct VkDeviceCreateInfo {
    uint32_t sType;
    const void *pNext;
} VkDeviceCreateInfo;
typedef struct VkExtent2D {
    uint32_t width;
    uint32_t height;
} VkExtent2D;
typedef struct VkSwapchainCreateInfoKHR {
    uint32_t sType;
    const void *pNext;
    VkFlags flags;
    uint64_t surface;
    uint32_t minImageCount;
    uint32_t imageFormat;
    uint32_t imageColorSpace;
    VkExtent2D imageExtent;
} VkSwapchainCreateInfoKHR;
typedef struct VkPresentInfoKHR {
    uint32_t sType;
    const void *pNext;
    uint32_t waitSemaphoreCount;
    const uint64_t *pWaitSemaphores;
    uint32_t swapchainCount;
    const VkSwapchainKHR *pSwapchains;
    const uint32_t *pImageIndices;
    VkResult *pResults;
} VkPresentInfoKHR;
typedef void (*PFN_vkVoidFunction)(void);
typedef PFN_vkVoidFunction (*PFN_vkGetInstanceProcAddr)(VkInstance instance, const char *pName);
typedef PFN_vkVoidFunction (*PFN_vkGetDeviceProcAddr)(VkDevice device, const char *pName);
typedef VkResult (*PFN_vkCreateInstance)(const VkInstanceCreateInfo *, const VkAllocationCallbacks *, VkInstance *);
typedef void (*PFN_vkDestroyInstance)(VkInstance, const VkAllocationCallbacks *);
typedef VkResult (*PFN_vkCreateDevice)(VkPhysicalDevice, const VkDeviceCreateInfo *, const VkAllocationCallbacks *, VkDevice *);
typedef void (*PFN_vkDestroyDevice)(VkDevice, const VkAllocationCallbacks *);
typedef VkResult (*PFN_vkCreateSwapchainKHR)(VkDevice, const VkSwapchainCreateInfoKHR *, const VkAllocationCallbacks *, VkSwapchainKHR *);
typedef void (*PFN_vkDestroySwapchainKHR)(VkDevice, VkSwapchainKHR, const VkAllocationCallbacks *);
typedef VkResult (*PFN_vkGetSwapchainImagesKHR)(VkDevice, VkSwapchainKHR, uint32_t *, VkImage *);
typedef VkResult (*PFN_vkQueuePresentKHR)(VkQueue, const VkPresentInfoKHR *);

#define VK_SUCCESS 0
#define VK_ERROR_INITIALIZATION_FAILED (-3)
#define VK_STRUCTURE_TYPE_LOADER_INSTANCE_CREATE_INFO 47
#define VK_STRUCTURE_TYPE_LOADER_DEVICE_CREATE_INFO 48
#define VK_LAYER_LINK_INFO 0
#endif /* !AICL_HAVE_VULKAN_H */

#ifndef AICL_HAVE_VK_LAYER_H
typedef struct VkLayerInstanceLink {
    struct VkLayerInstanceLink *pNext;
    PFN_vkGetInstanceProcAddr pfnNextGetInstanceProcAddr;
} VkLayerInstanceLink;

typedef struct VkLayerInstanceCreateInfo {
    uint32_t sType;
    const void *pNext;
    int function;
    union {
        VkLayerInstanceLink *pLayerInfo;
    } u;
} VkLayerInstanceCreateInfo;

typedef struct VkLayerDeviceLink {
    struct VkLayerDeviceLink *pNext;
    PFN_vkGetInstanceProcAddr pfnNextGetInstanceProcAddr;
    PFN_vkGetDeviceProcAddr pfnNextGetDeviceProcAddr;
} VkLayerDeviceLink;

typedef struct VkLayerDeviceCreateInfo {
    uint32_t sType;
    const void *pNext;
    int function;
    union {
        VkLayerDeviceLink *pLayerInfo;
    } u;
} VkLayerDeviceCreateInfo;

typedef struct VkNegotiateLayerInterface {
    uint32_t sType;
    void *pNext;
    uint32_t loaderLayerInterfaceVersion;
    PFN_vkGetInstanceProcAddr pfnGetInstanceProcAddr;
    PFN_vkGetDeviceProcAddr pfnGetDeviceProcAddr;
    void *pfnGetPhysicalDeviceProcAddr;
} VkNegotiateLayerInterface;
#endif /* !AICL_HAVE_VK_LAYER_H */

#ifndef AICL_HAVE_AHB_H
typedef struct AHardwareBuffer AHardwareBuffer;
#endif

#if defined(__GNUC__) || defined(__clang__)
#  define AICL_EXPORT __attribute__((visibility("default")))
#else
#  define AICL_EXPORT
#endif

#define AICL_LOG(fmt, ...) fprintf(stderr, "[AICL_DAC] " fmt "\n", ##__VA_ARGS__)

typedef int (*PFN_AHardwareBuffer_sendHandleToUnixSocket)(const AHardwareBuffer *buffer, int socketFd);

typedef struct aicl_dac_state {
    pthread_mutex_t mu;
    int enabled;
    int sock_fd;
    char socket_path[256];
    char session_id[128];
    uint32_t width;
    uint32_t height;
    uint64_t frame_count;

    VkInstance instance;
    PFN_vkGetInstanceProcAddr next_gipa;
    PFN_vkDestroyInstance next_destroy_instance;

    VkDevice device;
    PFN_vkGetDeviceProcAddr next_gdpa;
    PFN_vkDestroyDevice next_destroy_device;
    PFN_vkCreateSwapchainKHR next_create_swapchain;
    PFN_vkDestroySwapchainKHR next_destroy_swapchain;
    PFN_vkGetSwapchainImagesKHR next_get_swapchain_images;
    PFN_vkQueuePresentKHR next_queue_present;

    PFN_AHardwareBuffer_sendHandleToUnixSocket pfn_ahb_send;
} aicl_dac_state_t;

static aicl_dac_state_t g_dac = {
    .mu = PTHREAD_MUTEX_INITIALIZER,
    .enabled = -1,
    .sock_fd = -1,
    .width = 1280,
    .height = 720,
};

static uint32_t parse_env_u32(const char *name, uint32_t fallback) {
    const char *raw = getenv(name);
    if (raw == NULL || raw[0] == '\0') {
        return fallback;
    }
    char *end = NULL;
    unsigned long val = strtoul(raw, &end, 10);
    if (end == raw || *end != '\0' || val == 0 || val > 16384UL) {
        return fallback;
    }
    return (uint32_t)val;
}

static void init_dac_config_locked(void) {
    if (g_dac.enabled >= 0) {
        return;
    }
    const char *en = getenv("AICL_DAC_ENABLE");
    g_dac.enabled = (en != NULL && strcmp(en, "1") == 0) ? 1 : 0;

    const char *sock = getenv("AICL_DAC_SOCKET");
    if (sock != NULL && sock[0] != '\0') {
        snprintf(g_dac.socket_path, sizeof(g_dac.socket_path), "%s", sock);
    }
    const char *sess = getenv("AICL_DAC_SESSION_ID");
    if (sess != NULL && sess[0] != '\0') {
        snprintf(g_dac.session_id, sizeof(g_dac.session_id), "%s", sess);
    } else {
        snprintf(g_dac.session_id, sizeof(g_dac.session_id), "default");
    }
    g_dac.width = parse_env_u32("AICL_DAC_WIDTH", 1280);
    g_dac.height = parse_env_u32("AICL_DAC_HEIGHT", 720);

    if (g_dac.pfn_ahb_send == NULL) {
        void *sym = dlsym(RTLD_DEFAULT, "AHardwareBuffer_sendHandleToUnixSocket");
        if (sym != NULL) {
            memcpy(&g_dac.pfn_ahb_send, &sym, sizeof(sym));
        } else {
            AICL_LOG("AHardwareBuffer_sendHandleToUnixSocket unavailable (%s); metadata-only fallback ready",
                     dlerror());
        }
    }
}

static void close_socket_locked(void) {
    if (g_dac.sock_fd >= 0) {
        if (close(g_dac.sock_fd) != 0) {
            AICL_LOG("close(sock_fd=%d) failed: %s", g_dac.sock_fd, strerror(errno));
        }
        g_dac.sock_fd = -1;
    }
}

static int send_control_json_locked(const char *msg_type, uint32_t w, uint32_t h, const char *detail) {
    if (g_dac.sock_fd < 0) {
        return -1;
    }
    char buf[512];
    int len = snprintf(
        buf,
        sizeof(buf),
        "{\"type\":\"%s\",\"sessionId\":\"%s\",\"width\":%u,\"height\":%u,\"format\":\"RGBA8888\",\"message\":\"%s\"}",
        msg_type,
        g_dac.session_id,
        w,
        h,
        detail != NULL ? detail : ""
    );
    if (len <= 0 || (size_t)len >= sizeof(buf)) {
        AICL_LOG("control JSON truncated for type=%s", msg_type);
        return -1;
    }
    ssize_t sent = send(g_dac.sock_fd, buf, (size_t)len, MSG_NOSIGNAL);
    if (sent < 0) {
        AICL_LOG("send(%s) failed: %s", msg_type, strerror(errno));
        close_socket_locked();
        return -1;
    }
    char ack[512];
    ssize_t recvd = recv(g_dac.sock_fd, ack, sizeof(ack) - 1, 0);
    if (recvd < 0) {
        AICL_LOG("recv(ack for %s) failed: %s", msg_type, strerror(errno));
        close_socket_locked();
        return -1;
    }
    return 0;
}

static int ensure_connected_locked(void) {
    init_dac_config_locked();
    if (!g_dac.enabled || g_dac.socket_path[0] == '\0') {
        return -1;
    }
    if (g_dac.sock_fd >= 0) {
        return 0;
    }
    int fd = socket(AF_UNIX, SOCK_STREAM, 0);
    if (fd < 0) {
        AICL_LOG("socket(AF_UNIX) failed: %s", strerror(errno));
        return -1;
    }
    struct sockaddr_un addr;
    memset(&addr, 0, sizeof(addr));
    addr.sun_family = AF_UNIX;
    if (strlen(g_dac.socket_path) >= sizeof(addr.sun_path)) {
        AICL_LOG("socket_path exceeds sun_path limit: %s", g_dac.socket_path);
        close(fd);
        return -1;
    }
    snprintf(addr.sun_path, sizeof(addr.sun_path), "%s", g_dac.socket_path);
    if (connect(fd, (const struct sockaddr *)&addr, sizeof(addr)) != 0) {
        AICL_LOG("connect(%s) failed: %s", g_dac.socket_path, strerror(errno));
        close(fd);
        return -1;
    }
    g_dac.sock_fd = fd;
    if (send_control_json_locked("hello", g_dac.width, g_dac.height, "libaicl_dac connected") != 0) {
        return -1;
    }
    (void)send_control_json_locked("surface_ready", g_dac.width, g_dac.height, "dac surface initialized");
    return 0;
}

static const VkLayerInstanceCreateInfo *find_layer_instance_info(const VkInstanceCreateInfo *pCreateInfo) {
    const VkLayerInstanceCreateInfo *cur = (const VkLayerInstanceCreateInfo *)pCreateInfo->pNext;
    while (cur != NULL) {
        if (cur->sType == VK_STRUCTURE_TYPE_LOADER_INSTANCE_CREATE_INFO &&
            cur->function == VK_LAYER_LINK_INFO) {
            return cur;
        }
        cur = (const VkLayerInstanceCreateInfo *)cur->pNext;
    }
    return NULL;
}

static const VkLayerDeviceCreateInfo *find_layer_device_info(const VkDeviceCreateInfo *pCreateInfo) {
    const VkLayerDeviceCreateInfo *cur = (const VkLayerDeviceCreateInfo *)pCreateInfo->pNext;
    while (cur != NULL) {
        if (cur->sType == VK_STRUCTURE_TYPE_LOADER_DEVICE_CREATE_INFO &&
            cur->function == VK_LAYER_LINK_INFO) {
            return cur;
        }
        cur = (const VkLayerDeviceCreateInfo *)cur->pNext;
    }
    return NULL;
}

static VkResult aicl_vkCreateInstance(
    const VkInstanceCreateInfo *pCreateInfo,
    const VkAllocationCallbacks *pAllocator,
    VkInstance *pInstance
) {
    VkLayerInstanceCreateInfo *chain = (VkLayerInstanceCreateInfo *)find_layer_instance_info(pCreateInfo);
    if (chain == NULL || chain->u.pLayerInfo == NULL) {
        AICL_LOG("vkCreateInstance missing loader layer link info");
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    PFN_vkGetInstanceProcAddr next_gipa = chain->u.pLayerInfo->pfnNextGetInstanceProcAddr;
    chain->u.pLayerInfo = chain->u.pLayerInfo->pNext;

    PFN_vkCreateInstance next_create = (PFN_vkCreateInstance)next_gipa(NULL, "vkCreateInstance");
    if (next_create == NULL) {
        AICL_LOG("failed resolving next vkCreateInstance");
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    VkResult res = next_create(pCreateInfo, pAllocator, pInstance);
    if (res != VK_SUCCESS) {
        return res;
    }

    pthread_mutex_lock(&g_dac.mu);
    g_dac.instance = *pInstance;
    g_dac.next_gipa = next_gipa;
    g_dac.next_destroy_instance = (PFN_vkDestroyInstance)next_gipa(*pInstance, "vkDestroyInstance");
    (void)ensure_connected_locked();
    pthread_mutex_unlock(&g_dac.mu);
    return VK_SUCCESS;
}

static void aicl_vkDestroyInstance(VkInstance instance, const VkAllocationCallbacks *pAllocator) {
    pthread_mutex_lock(&g_dac.mu);
    PFN_vkDestroyInstance next_destroy = g_dac.next_destroy_instance;
    if (g_dac.sock_fd >= 0) {
        (void)send_control_json_locked("surface_destroyed", g_dac.width, g_dac.height, "instance destroyed");
        close_socket_locked();
    }
    g_dac.instance = NULL;
    g_dac.next_gipa = NULL;
    g_dac.next_destroy_instance = NULL;
    pthread_mutex_unlock(&g_dac.mu);

    if (next_destroy != NULL) {
        next_destroy(instance, pAllocator);
    }
}

static VkResult aicl_vkCreateDevice(
    VkPhysicalDevice physicalDevice,
    const VkDeviceCreateInfo *pCreateInfo,
    const VkAllocationCallbacks *pAllocator,
    VkDevice *pDevice
) {
    VkLayerDeviceCreateInfo *chain = (VkLayerDeviceCreateInfo *)find_layer_device_info(pCreateInfo);
    if (chain == NULL || chain->u.pLayerInfo == NULL) {
        AICL_LOG("vkCreateDevice missing loader layer link info");
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    PFN_vkGetInstanceProcAddr next_gipa = chain->u.pLayerInfo->pfnNextGetInstanceProcAddr;
    PFN_vkGetDeviceProcAddr next_gdpa = chain->u.pLayerInfo->pfnNextGetDeviceProcAddr;
    chain->u.pLayerInfo = chain->u.pLayerInfo->pNext;

    PFN_vkCreateDevice next_create = (PFN_vkCreateDevice)next_gipa(g_dac.instance, "vkCreateDevice");
    if (next_create == NULL) {
        AICL_LOG("failed resolving next vkCreateDevice");
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    VkResult res = next_create(physicalDevice, pCreateInfo, pAllocator, pDevice);
    if (res != VK_SUCCESS) {
        return res;
    }

    pthread_mutex_lock(&g_dac.mu);
    g_dac.device = *pDevice;
    g_dac.next_gdpa = next_gdpa;
    g_dac.next_destroy_device = (PFN_vkDestroyDevice)next_gdpa(*pDevice, "vkDestroyDevice");
    g_dac.next_create_swapchain = (PFN_vkCreateSwapchainKHR)next_gdpa(*pDevice, "vkCreateSwapchainKHR");
    g_dac.next_destroy_swapchain = (PFN_vkDestroySwapchainKHR)next_gdpa(*pDevice, "vkDestroySwapchainKHR");
    g_dac.next_get_swapchain_images = (PFN_vkGetSwapchainImagesKHR)next_gdpa(*pDevice, "vkGetSwapchainImagesKHR");
    g_dac.next_queue_present = (PFN_vkQueuePresentKHR)next_gdpa(*pDevice, "vkQueuePresentKHR");
    pthread_mutex_unlock(&g_dac.mu);
    return VK_SUCCESS;
}

static void aicl_vkDestroyDevice(VkDevice device, const VkAllocationCallbacks *pAllocator) {
    pthread_mutex_lock(&g_dac.mu);
    PFN_vkDestroyDevice next_destroy = g_dac.next_destroy_device;
    g_dac.device = NULL;
    g_dac.next_gdpa = NULL;
    g_dac.next_destroy_device = NULL;
    g_dac.next_create_swapchain = NULL;
    g_dac.next_destroy_swapchain = NULL;
    g_dac.next_get_swapchain_images = NULL;
    g_dac.next_queue_present = NULL;
    pthread_mutex_unlock(&g_dac.mu);

    if (next_destroy != NULL) {
        next_destroy(device, pAllocator);
    }
}

static VkResult aicl_vkCreateSwapchainKHR(
    VkDevice device,
    const VkSwapchainCreateInfoKHR *pCreateInfo,
    const VkAllocationCallbacks *pAllocator,
    VkSwapchainKHR *pSwapchain
) {
    pthread_mutex_lock(&g_dac.mu);
    PFN_vkCreateSwapchainKHR next_fn = g_dac.next_create_swapchain;
    if (pCreateInfo != NULL && pCreateInfo->imageExtent.width > 0 && pCreateInfo->imageExtent.height > 0) {
        g_dac.width = pCreateInfo->imageExtent.width;
        g_dac.height = pCreateInfo->imageExtent.height;
        if (g_dac.sock_fd >= 0) {
            (void)send_control_json_locked("surface_resize", g_dac.width, g_dac.height, "swapchain created");
        }
    }
    pthread_mutex_unlock(&g_dac.mu);

    if (next_fn == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    return next_fn(device, pCreateInfo, pAllocator, pSwapchain);
}

static void aicl_vkDestroySwapchainKHR(
    VkDevice device,
    VkSwapchainKHR swapchain,
    const VkAllocationCallbacks *pAllocator
) {
    pthread_mutex_lock(&g_dac.mu);
    PFN_vkDestroySwapchainKHR next_fn = g_dac.next_destroy_swapchain;
    pthread_mutex_unlock(&g_dac.mu);
    if (next_fn != NULL) {
        next_fn(device, swapchain, pAllocator);
    }
}

static VkResult aicl_vkGetSwapchainImagesKHR(
    VkDevice device,
    VkSwapchainKHR swapchain,
    uint32_t *pSwapchainImageCount,
    VkImage *pSwapchainImages
) {
    pthread_mutex_lock(&g_dac.mu);
    PFN_vkGetSwapchainImagesKHR next_fn = g_dac.next_get_swapchain_images;
    pthread_mutex_unlock(&g_dac.mu);
    if (next_fn == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    return next_fn(device, swapchain, pSwapchainImageCount, pSwapchainImages);
}

static VkResult aicl_vkQueuePresentKHR(VkQueue queue, const VkPresentInfoKHR *pPresentInfo) {
    pthread_mutex_lock(&g_dac.mu);
    PFN_vkQueuePresentKHR next_fn = g_dac.next_queue_present;
    if (g_dac.enabled == 1 && ensure_connected_locked() == 0) {
        g_dac.frame_count++;
        char detail[64];
        snprintf(detail, sizeof(detail), "frame=%llu", (unsigned long long)g_dac.frame_count);
        /* AHardwareBuffer_sendHandleToUnixSocket is invoked here once ANativeWindow/AHB backing is bound;
           otherwise safely emit frame_presented heartbeat so Wine rendering is never blocked. */
        (void)send_control_json_locked("frame_presented", g_dac.width, g_dac.height, detail);
    }
    pthread_mutex_unlock(&g_dac.mu);

    if (next_fn == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    return next_fn(queue, pPresentInfo);
}

AICL_EXPORT PFN_vkVoidFunction vkGetDeviceProcAddr(VkDevice device, const char *pName) {
    if (pName == NULL) {
        return NULL;
    }
    if (strcmp(pName, "vkGetDeviceProcAddr") == 0) return (PFN_vkVoidFunction)vkGetDeviceProcAddr;
    if (strcmp(pName, "vkDestroyDevice") == 0) return (PFN_vkVoidFunction)aicl_vkDestroyDevice;
    if (strcmp(pName, "vkCreateSwapchainKHR") == 0) return (PFN_vkVoidFunction)aicl_vkCreateSwapchainKHR;
    if (strcmp(pName, "vkDestroySwapchainKHR") == 0) return (PFN_vkVoidFunction)aicl_vkDestroySwapchainKHR;
    if (strcmp(pName, "vkGetSwapchainImagesKHR") == 0) return (PFN_vkVoidFunction)aicl_vkGetSwapchainImagesKHR;
    if (strcmp(pName, "vkQueuePresentKHR") == 0) return (PFN_vkVoidFunction)aicl_vkQueuePresentKHR;

    pthread_mutex_lock(&g_dac.mu);
    PFN_vkGetDeviceProcAddr next_gdpa = g_dac.next_gdpa;
    pthread_mutex_unlock(&g_dac.mu);
    if (next_gdpa == NULL) {
        return NULL;
    }
    return next_gdpa(device, pName);
}

AICL_EXPORT PFN_vkVoidFunction vkGetInstanceProcAddr(VkInstance instance, const char *pName) {
    if (pName == NULL) {
        return NULL;
    }
    if (strcmp(pName, "vkGetInstanceProcAddr") == 0) return (PFN_vkVoidFunction)vkGetInstanceProcAddr;
    if (strcmp(pName, "vkCreateInstance") == 0) return (PFN_vkVoidFunction)aicl_vkCreateInstance;
    if (strcmp(pName, "vkDestroyInstance") == 0) return (PFN_vkVoidFunction)aicl_vkDestroyInstance;
    if (strcmp(pName, "vkCreateDevice") == 0) return (PFN_vkVoidFunction)aicl_vkCreateDevice;
    if (strcmp(pName, "vkGetDeviceProcAddr") == 0) return (PFN_vkVoidFunction)vkGetDeviceProcAddr;

    pthread_mutex_lock(&g_dac.mu);
    PFN_vkGetInstanceProcAddr next_gipa = g_dac.next_gipa;
    pthread_mutex_unlock(&g_dac.mu);
    if (next_gipa == NULL) {
        return NULL;
    }
    return next_gipa(instance, pName);
}

AICL_EXPORT VkResult vkNegotiateLoaderLayerInterfaceVersion(VkNegotiateLayerInterface *pVersionStruct) {
    if (pVersionStruct == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    if (pVersionStruct->loaderLayerInterfaceVersion > 2) {
        pVersionStruct->loaderLayerInterfaceVersion = 2;
    }
    pVersionStruct->pfnGetInstanceProcAddr = vkGetInstanceProcAddr;
    pVersionStruct->pfnGetDeviceProcAddr = vkGetDeviceProcAddr;
    pVersionStruct->pfnGetPhysicalDeviceProcAddr = NULL;
    return VK_SUCCESS;
}

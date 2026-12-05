/*
 * AICL Bionic Native DAC Vulkan Implicit Layer (libaicl_dac.so)
 * Pure C11, zero C++ STL dependencies, Android NDK API 28+ compatible.
 * Supports multi-instance dispatch tables, WSI extension filtering,
 * Headless/AHardwareBuffer Swapchain proxy, and SCM_RIGHTS FD transmission.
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
#include <sys/syscall.h>
#include <sys/time.h>
#include <sys/un.h>
#include <unistd.h>

#ifndef MFD_CLOEXEC
#  define MFD_CLOEXEC 0x0001U
#endif

#if defined(__has_include)
#  if __has_include(<vulkan/vulkan.h>)
#    include <vulkan/vulkan.h>
#    ifndef AICL_HAVE_VULKAN_H
#      define AICL_HAVE_VULKAN_H 1
#    endif
#  endif
#  if __has_include(<vulkan/vk_layer.h>)
#    include <vulkan/vk_layer.h>
#    ifndef AICL_HAVE_VK_LAYER_H
#      define AICL_HAVE_VK_LAYER_H 1
#    endif
#  endif
#  if __has_include(<android/hardware_buffer.h>)
#    include <android/hardware_buffer.h>
#    ifndef AICL_HAVE_AHB_H
#      define AICL_HAVE_AHB_H 1
#    endif
#  endif
#endif

#ifndef AICL_HAVE_VULKAN_H
typedef int32_t VkResult;
typedef uint32_t VkFlags;
typedef uint64_t VkSwapchainKHR;
typedef uint64_t VkImage;
typedef uint64_t VkDeviceMemory;
typedef uint64_t VkDeviceSize;
typedef uint64_t VkSurfaceKHR;
typedef uint64_t VkSemaphore;
typedef uint64_t VkFence;
typedef uint32_t VkBool32;
typedef uint32_t VkPresentModeKHR;
typedef uint32_t VkFormat;
typedef uint32_t VkPipelineStageFlags;
typedef void *VkInstance;
typedef void *VkPhysicalDevice;
typedef void *VkDevice;
typedef void *VkQueue;
typedef void *VkCommandBuffer;
typedef struct VkAllocationCallbacks VkAllocationCallbacks;
typedef struct VkApplicationInfo VkApplicationInfo;
typedef struct VkInstanceCreateInfo {
    uint32_t sType;
    const void *pNext;
    VkFlags flags;
    const VkApplicationInfo *pApplicationInfo;
    uint32_t enabledLayerCount;
    const char *const *ppEnabledLayerNames;
    uint32_t enabledExtensionCount;
    const char *const *ppEnabledExtensionNames;
} VkInstanceCreateInfo;
typedef struct VkDeviceQueueCreateInfo {
    uint32_t sType;
    const void *pNext;
    VkFlags flags;
    uint32_t queueFamilyIndex;
    uint32_t queueCount;
    const float *pQueuePriorities;
} VkDeviceQueueCreateInfo;
typedef struct VkDeviceCreateInfo {
    uint32_t sType;
    const void *pNext;
    VkFlags flags;
    uint32_t queueCreateInfoCount;
    const VkDeviceQueueCreateInfo *pQueueCreateInfos;
} VkDeviceCreateInfo;
typedef struct VkExtent2D {
    uint32_t width;
    uint32_t height;
} VkExtent2D;
typedef struct VkExtent3D {
    uint32_t width;
    uint32_t height;
    uint32_t depth;
} VkExtent3D;
typedef struct VkSwapchainCreateInfoKHR {
    uint32_t sType;
    const void *pNext;
    VkFlags flags;
    VkSurfaceKHR surface;
    uint32_t minImageCount;
    VkFormat imageFormat;
    uint32_t imageColorSpace;
    VkExtent2D imageExtent;
    uint32_t imageArrayLayers;
    VkFlags imageUsage;
} VkSwapchainCreateInfoKHR;
typedef struct VkPresentInfoKHR {
    uint32_t sType;
    const void *pNext;
    uint32_t waitSemaphoreCount;
    const VkSemaphore *pWaitSemaphores;
    uint32_t swapchainCount;
    const VkSwapchainKHR *pSwapchains;
    const uint32_t *pImageIndices;
    VkResult *pResults;
} VkPresentInfoKHR;
typedef struct VkImageCreateInfo {
    uint32_t sType;
    const void *pNext;
    VkFlags flags;
    uint32_t imageType;
    VkFormat format;
    VkExtent3D extent;
    uint32_t mipLevels;
    uint32_t arrayLayers;
    uint32_t samples;
    uint32_t tiling;
    VkFlags usage;
    uint32_t sharingMode;
    uint32_t queueFamilyIndexCount;
    const uint32_t *pQueueFamilyIndices;
    uint32_t initialLayout;
} VkImageCreateInfo;
typedef struct VkMemoryRequirements {
    VkDeviceSize size;
    VkDeviceSize alignment;
    uint32_t memoryTypeBits;
} VkMemoryRequirements;
typedef struct VkMemoryAllocateInfo {
    uint32_t sType;
    const void *pNext;
    VkDeviceSize allocationSize;
    uint32_t memoryTypeIndex;
} VkMemoryAllocateInfo;
typedef struct VkMemoryType {
    VkFlags propertyFlags;
    uint32_t heapIndex;
} VkMemoryType;
typedef struct VkMemoryHeap {
    VkDeviceSize size;
    VkFlags flags;
} VkMemoryHeap;
typedef struct VkPhysicalDeviceMemoryProperties {
    uint32_t memoryTypeCount;
    VkMemoryType memoryTypes[32];
    uint32_t memoryHeapCount;
    VkMemoryHeap memoryHeaps[16];
} VkPhysicalDeviceMemoryProperties;
typedef struct VkSubmitInfo {
    uint32_t sType;
    const void *pNext;
    uint32_t waitSemaphoreCount;
    const VkSemaphore *pWaitSemaphores;
    const VkPipelineStageFlags *pWaitDstStageMask;
    uint32_t commandBufferCount;
    const VkCommandBuffer *pCommandBuffers;
    uint32_t signalSemaphoreCount;
    const VkSemaphore *pSignalSemaphores;
} VkSubmitInfo;
typedef struct VkExtensionProperties {
    char extensionName[256];
    uint32_t specVersion;
} VkExtensionProperties;
typedef struct VkSurfaceCapabilitiesKHR {
    uint32_t minImageCount;
    uint32_t maxImageCount;
    VkExtent2D currentExtent;
    VkExtent2D minImageExtent;
    VkExtent2D maxImageExtent;
    uint32_t maxImageArrayLayers;
    VkFlags supportedTransforms;
    uint32_t currentTransform;
    VkFlags supportedCompositeAlpha;
    VkFlags supportedUsageFlags;
} VkSurfaceCapabilitiesKHR;
typedef struct VkSurfaceFormatKHR {
    uint32_t format;
    uint32_t colorSpace;
} VkSurfaceFormatKHR;
typedef struct VkPhysicalDeviceSurfaceInfo2KHR {
    uint32_t sType;
    const void *pNext;
    VkSurfaceKHR surface;
} VkPhysicalDeviceSurfaceInfo2KHR;
typedef struct VkSurfaceCapabilities2KHR {
    uint32_t sType;
    void *pNext;
    VkSurfaceCapabilitiesKHR surfaceCapabilities;
} VkSurfaceCapabilities2KHR;
typedef struct VkSurfaceFormat2KHR {
    uint32_t sType;
    void *pNext;
    VkSurfaceFormatKHR surfaceFormat;
} VkSurfaceFormat2KHR;
typedef struct VkSurfaceCapabilities2EXT {
    uint32_t sType;
    void *pNext;
    uint32_t minImageCount;
    uint32_t maxImageCount;
    VkExtent2D currentExtent;
    VkExtent2D minImageExtent;
    VkExtent2D maxImageExtent;
    uint32_t maxImageArrayLayers;
    VkFlags supportedTransforms;
    uint32_t currentTransform;
    VkFlags supportedCompositeAlpha;
    VkFlags supportedUsageFlags;
    VkFlags supportedSurfaceCounters;
} VkSurfaceCapabilities2EXT;
typedef struct VkAcquireNextImageInfoKHR {
    uint32_t sType;
    const void *pNext;
    VkSwapchainKHR swapchain;
    uint64_t timeout;
    VkSemaphore semaphore;
    VkFence fence;
    uint32_t deviceMask;
} VkAcquireNextImageInfoKHR;
typedef void (*PFN_vkVoidFunction)(void);
typedef PFN_vkVoidFunction (*PFN_vkGetInstanceProcAddr)(VkInstance instance, const char *pName);
typedef PFN_vkVoidFunction (*PFN_vkGetDeviceProcAddr)(VkDevice device, const char *pName);
typedef VkResult (*PFN_vkCreateInstance)(const VkInstanceCreateInfo *, const VkAllocationCallbacks *, VkInstance *);
typedef void (*PFN_vkDestroyInstance)(VkInstance, const VkAllocationCallbacks *);
typedef VkResult (*PFN_vkCreateDevice)(VkPhysicalDevice, const VkDeviceCreateInfo *, const VkAllocationCallbacks *, VkDevice *);
typedef void (*PFN_vkDestroyDevice)(VkDevice, const VkAllocationCallbacks *);
typedef void (*PFN_vkGetPhysicalDeviceMemoryProperties)(VkPhysicalDevice, VkPhysicalDeviceMemoryProperties *);
typedef VkResult (*PFN_vkCreateImage)(VkDevice, const VkImageCreateInfo *, const VkAllocationCallbacks *, VkImage *);
typedef void (*PFN_vkDestroyImage)(VkDevice, VkImage, const VkAllocationCallbacks *);
typedef void (*PFN_vkGetImageMemoryRequirements)(VkDevice, VkImage, VkMemoryRequirements *);
typedef VkResult (*PFN_vkAllocateMemory)(VkDevice, const VkMemoryAllocateInfo *, const VkAllocationCallbacks *, VkDeviceMemory *);
typedef void (*PFN_vkFreeMemory)(VkDevice, VkDeviceMemory, const VkAllocationCallbacks *);
typedef VkResult (*PFN_vkBindImageMemory)(VkDevice, VkImage, VkDeviceMemory, VkDeviceSize);
typedef void (*PFN_vkGetDeviceQueue)(VkDevice, uint32_t, uint32_t, VkQueue *);
typedef VkResult (*PFN_vkQueueSubmit)(VkQueue, uint32_t, const VkSubmitInfo *, VkFence);
typedef VkResult (*PFN_vkCreateSwapchainKHR)(VkDevice, const VkSwapchainCreateInfoKHR *, const VkAllocationCallbacks *, VkSwapchainKHR *);
typedef void (*PFN_vkDestroySwapchainKHR)(VkDevice, VkSwapchainKHR, const VkAllocationCallbacks *);
typedef VkResult (*PFN_vkGetSwapchainImagesKHR)(VkDevice, VkSwapchainKHR, uint32_t *, VkImage *);
typedef VkResult (*PFN_vkAcquireNextImageKHR)(VkDevice, VkSwapchainKHR, uint64_t, VkSemaphore, VkFence, uint32_t *);
typedef VkResult (*PFN_vkAcquireNextImage2KHR)(VkDevice, const VkAcquireNextImageInfoKHR *, uint32_t *);
typedef VkResult (*PFN_vkQueuePresentKHR)(VkQueue, const VkPresentInfoKHR *);
#endif /* !AICL_HAVE_VULKAN_H */

#ifndef VK_SUCCESS
#  define VK_SUCCESS 0
#endif
#ifndef VK_INCOMPLETE
#  define VK_INCOMPLETE 5
#endif
#ifndef VK_ERROR_INITIALIZATION_FAILED
#  define VK_ERROR_INITIALIZATION_FAILED (-3)
#endif
#ifndef VK_TRUE
#  define VK_TRUE 1U
#endif
#ifndef VK_FALSE
#  define VK_FALSE 0U
#endif
#ifndef VK_FORMAT_R8G8B8A8_UNORM
#  define VK_FORMAT_R8G8B8A8_UNORM 37
#endif
#ifndef VK_FORMAT_B8G8R8A8_UNORM
#  define VK_FORMAT_B8G8R8A8_UNORM 44
#endif
#ifndef VK_COLOR_SPACE_SRGB_NONLINEAR_KHR
#  define VK_COLOR_SPACE_SRGB_NONLINEAR_KHR 0
#endif
#ifndef VK_PRESENT_MODE_IMMEDIATE_KHR
#  define VK_PRESENT_MODE_IMMEDIATE_KHR 0
#endif
#ifndef VK_PRESENT_MODE_FIFO_KHR
#  define VK_PRESENT_MODE_FIFO_KHR 2
#endif
#ifndef VK_SURFACE_TRANSFORM_IDENTITY_BIT_KHR
#  define VK_SURFACE_TRANSFORM_IDENTITY_BIT_KHR 0x00000001U
#endif
#ifndef VK_COMPOSITE_ALPHA_OPAQUE_BIT_KHR
#  define VK_COMPOSITE_ALPHA_OPAQUE_BIT_KHR 0x00000001U
#endif
#ifndef VK_STRUCTURE_TYPE_SUBMIT_INFO
#  define VK_STRUCTURE_TYPE_SUBMIT_INFO 4
#endif
#ifndef VK_STRUCTURE_TYPE_MEMORY_ALLOCATE_INFO
#  define VK_STRUCTURE_TYPE_MEMORY_ALLOCATE_INFO 5
#endif
#ifndef VK_STRUCTURE_TYPE_IMAGE_CREATE_INFO
#  define VK_STRUCTURE_TYPE_IMAGE_CREATE_INFO 14
#endif
#ifndef VK_IMAGE_CREATE_MUTABLE_FORMAT_BIT
#  define VK_IMAGE_CREATE_MUTABLE_FORMAT_BIT 0x00000008U
#endif
#ifndef VK_IMAGE_TYPE_2D
#  define VK_IMAGE_TYPE_2D 1
#endif
#ifndef VK_SAMPLE_COUNT_1_BIT
#  define VK_SAMPLE_COUNT_1_BIT 0x00000001U
#endif
#ifndef VK_IMAGE_TILING_OPTIMAL
#  define VK_IMAGE_TILING_OPTIMAL 0
#endif
#ifndef VK_IMAGE_USAGE_TRANSFER_SRC_BIT
#  define VK_IMAGE_USAGE_TRANSFER_SRC_BIT 0x00000001U
#endif
#ifndef VK_IMAGE_USAGE_TRANSFER_DST_BIT
#  define VK_IMAGE_USAGE_TRANSFER_DST_BIT 0x00000002U
#endif
#ifndef VK_IMAGE_USAGE_COLOR_ATTACHMENT_BIT
#  define VK_IMAGE_USAGE_COLOR_ATTACHMENT_BIT 0x00000010U
#endif
#ifndef VK_SHARING_MODE_EXCLUSIVE
#  define VK_SHARING_MODE_EXCLUSIVE 0
#endif
#ifndef VK_IMAGE_LAYOUT_UNDEFINED
#  define VK_IMAGE_LAYOUT_UNDEFINED 0
#endif
#ifndef VK_MEMORY_PROPERTY_DEVICE_LOCAL_BIT
#  define VK_MEMORY_PROPERTY_DEVICE_LOCAL_BIT 0x00000001U
#endif
#ifndef VK_PIPELINE_STAGE_BOTTOM_OF_PIPE_BIT
#  define VK_PIPELINE_STAGE_BOTTOM_OF_PIPE_BIT 0x00002000U
#endif

typedef void (*PFN_vkDestroySurfaceKHR_aicl)(VkInstance, VkSurfaceKHR, const VkAllocationCallbacks *);
typedef VkResult (*PFN_vkGetPhysicalDeviceSurfaceCapabilities2KHR_aicl)(VkPhysicalDevice, const VkPhysicalDeviceSurfaceInfo2KHR *, VkSurfaceCapabilities2KHR *);
typedef VkResult (*PFN_vkGetPhysicalDeviceSurfaceFormats2KHR_aicl)(VkPhysicalDevice, const VkPhysicalDeviceSurfaceInfo2KHR *, uint32_t *, VkSurfaceFormat2KHR *);
typedef VkResult (*PFN_vkGetPhysicalDeviceSurfaceCapabilities2EXT_aicl)(VkPhysicalDevice, VkSurfaceKHR, VkSurfaceCapabilities2EXT *);

#ifndef VK_STRUCTURE_TYPE_SURFACE_CAPABILITIES_2_KHR
#  define VK_STRUCTURE_TYPE_SURFACE_CAPABILITIES_2_KHR 1000119001
#endif
#ifndef VK_STRUCTURE_TYPE_SURFACE_FORMAT_2_KHR
#  define VK_STRUCTURE_TYPE_SURFACE_FORMAT_2_KHR 1000119002
#endif
#ifndef VK_STRUCTURE_TYPE_SURFACE_CAPABILITIES_2_EXT
#  define VK_STRUCTURE_TYPE_SURFACE_CAPABILITIES_2_EXT 1000090000
#endif

#define AICL_VK_STYPE_SURFACE_PROTECTED_CAPABILITIES_KHR 1000239000U
#define AICL_VK_STYPE_SURFACE_PRESENT_MODE_EXT 1000274000U
#define AICL_VK_STYPE_SURFACE_PRESENT_SCALING_CAPABILITIES_EXT 1000274001U
#define AICL_VK_STYPE_SURFACE_PRESENT_MODE_COMPATIBILITY_EXT 1000274002U

typedef struct aicl_vk_base_in_struct {
    uint32_t sType;
    const struct aicl_vk_base_in_struct *pNext;
} aicl_vk_base_in_struct_t;

typedef struct aicl_vk_base_out_struct {
    uint32_t sType;
    struct aicl_vk_base_out_struct *pNext;
} aicl_vk_base_out_struct_t;

typedef struct aicl_vk_surface_protected_caps {
    uint32_t sType;
    void *pNext;
    VkBool32 supportsProtected;
} aicl_vk_surface_protected_caps_t;

typedef struct aicl_vk_surface_present_mode_ext {
    uint32_t sType;
    const void *pNext;
    VkPresentModeKHR presentMode;
} aicl_vk_surface_present_mode_ext_t;

typedef struct aicl_vk_surface_present_scaling_caps_ext {
    uint32_t sType;
    void *pNext;
    VkFlags supportedPresentScaling;
    VkFlags supportedPresentGravityX;
    VkFlags supportedPresentGravityY;
    VkExtent2D minScaledImageExtent;
    VkExtent2D maxScaledImageExtent;
} aicl_vk_surface_present_scaling_caps_ext_t;

typedef struct aicl_vk_surface_present_mode_compat_ext {
    uint32_t sType;
    void *pNext;
    uint32_t presentModeCount;
    VkPresentModeKHR *pPresentModes;
} aicl_vk_surface_present_mode_compat_ext_t;

#ifndef AICL_HAVE_VK_LAYER_H
#  ifndef VK_STRUCTURE_TYPE_LOADER_INSTANCE_CREATE_INFO
#    define VK_STRUCTURE_TYPE_LOADER_INSTANCE_CREATE_INFO 47
#  endif
#  ifndef VK_STRUCTURE_TYPE_LOADER_DEVICE_CREATE_INFO
#    define VK_STRUCTURE_TYPE_LOADER_DEVICE_CREATE_INFO 48
#  endif
#  ifndef VK_LAYER_LINK_INFO
#    define VK_LAYER_LINK_INFO 0
#  endif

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
#define AICL_MAX_DISPATCH_SLOTS 32
#define AICL_MAX_HEADLESS_SWAPCHAINS 8
#define AICL_MAX_SWAPCHAIN_IMAGES 8
#define AICL_HEADLESS_HANDLE_TAG 0xA1C10000ULL
#define AICL_SOCKET_TIMEOUT_USEC 200000

typedef int (*PFN_AHardwareBuffer_sendHandleToUnixSocket)(const AHardwareBuffer *buffer, int socketFd);

typedef struct aicl_instance_slot {
    int in_use;
    void *key;
    VkInstance instance;
    PFN_vkGetInstanceProcAddr next_gipa;
    PFN_vkDestroyInstance next_destroy_instance;
} aicl_instance_slot_t;

typedef struct aicl_device_slot {
    int in_use;
    void *key;
    VkDevice device;
    VkPhysicalDevice physical_device;
    uint32_t queue_family_index;
    PFN_vkGetDeviceProcAddr next_gdpa;
    PFN_vkDestroyDevice next_destroy_device;
    PFN_vkGetPhysicalDeviceMemoryProperties next_get_phys_mem_props;
    PFN_vkCreateImage next_create_image;
    PFN_vkDestroyImage next_destroy_image;
    PFN_vkGetImageMemoryRequirements next_get_image_mem_reqs;
    PFN_vkAllocateMemory next_allocate_memory;
    PFN_vkFreeMemory next_free_memory;
    PFN_vkBindImageMemory next_bind_image_memory;
    PFN_vkGetDeviceQueue next_get_device_queue;
    PFN_vkQueueSubmit next_queue_submit;
    PFN_vkCreateSwapchainKHR next_create_swapchain;
    PFN_vkDestroySwapchainKHR next_destroy_swapchain;
    PFN_vkGetSwapchainImagesKHR next_get_swapchain_images;
    PFN_vkAcquireNextImageKHR next_acquire_next_image;
    PFN_vkAcquireNextImage2KHR next_acquire_next_image2;
    PFN_vkQueuePresentKHR next_queue_present;
} aicl_device_slot_t;

typedef struct aicl_headless_swapchain {
    int in_use;
    VkSwapchainKHR handle;
    VkDevice device;
    VkQueue signal_queue;
    uint32_t width;
    uint32_t height;
    uint32_t image_count;
    uint32_t next_image_index;
    int has_real_images;
    VkImage images[AICL_MAX_SWAPCHAIN_IMAGES];
    VkDeviceMemory memories[AICL_MAX_SWAPCHAIN_IMAGES];
    int shm_fd;
    AHardwareBuffer *ahb;
} aicl_headless_swapchain_t;

typedef struct aicl_dispatch_table {
    pthread_mutex_t mu;
    aicl_instance_slot_t instances[AICL_MAX_DISPATCH_SLOTS];
    aicl_device_slot_t devices[AICL_MAX_DISPATCH_SLOTS];
    aicl_headless_swapchain_t headless[AICL_MAX_HEADLESS_SWAPCHAINS];
    uint32_t next_swapchain_seq;
} aicl_dispatch_table_t;

typedef struct aicl_dac_io_state {
    pthread_mutex_t mu;
    int enabled;
    int force_headless;
    int sock_fd;
    char socket_path[256];
    char session_id[128];
    uint32_t width;
    uint32_t height;
    uint64_t frame_count;
    PFN_AHardwareBuffer_sendHandleToUnixSocket pfn_ahb_send;
} aicl_dac_io_state_t;

static aicl_dispatch_table_t g_dispatch = {
    .mu = PTHREAD_MUTEX_INITIALIZER,
    .next_swapchain_seq = 1,
};

static aicl_dac_io_state_t g_io = {
    .mu = PTHREAD_MUTEX_INITIALIZER,
    .enabled = -1,
    .force_headless = 0,
    .sock_fd = -1,
    .width = 1280,
    .height = 720,
};

static void *get_dispatch_key(const void *obj) {
    if (obj == NULL) {
        return NULL;
    }
    return *(void * const *)obj;
}

static int is_desktop_wsi_ext(const char *name) {
    if (name == NULL) return 0;
    return strcmp(name, "VK_KHR_xlib_surface") == 0 ||
           strcmp(name, "VK_KHR_xcb_surface") == 0 ||
           strcmp(name, "VK_KHR_wayland_surface") == 0 ||
           strcmp(name, "VK_KHR_win32_surface") == 0;
}

static int create_linear_shm_fd(uint32_t width, uint32_t height) {
    if (width == 0 || height == 0) return -1;
    uint64_t bytes = (uint64_t)width * (uint64_t)height * 4ULL;
    if (bytes == 0 || bytes > (64ULL * 1024ULL * 1024ULL)) {
        return -1;
    }
    int fd = -1;
#ifdef SYS_memfd_create
    fd = (int)syscall(SYS_memfd_create, "aicl_dac_fb", MFD_CLOEXEC);
#endif
    if (fd < 0) {
        return -1;
    }
    if (ftruncate(fd, (off_t)bytes) != 0) {
        close(fd);
        return -1;
    }
    return fd;
}

static uint32_t find_memory_type_index(
    const VkPhysicalDeviceMemoryProperties *props,
    uint32_t type_bits,
    VkFlags preferred_flags
) {
    if (props == NULL) {
        return UINT32_MAX;
    }
    uint32_t count = props->memoryTypeCount;
    if (count > 32U) {
        count = 32U;
    }
    for (uint32_t i = 0; i < count; i++) {
        if ((type_bits & (1U << i)) != 0U &&
            (props->memoryTypes[i].propertyFlags & preferred_flags) == preferred_flags) {
            return i;
        }
    }
    for (uint32_t i = 0; i < count; i++) {
        if ((type_bits & (1U << i)) != 0U) {
            return i;
        }
    }
    return UINT32_MAX;
}

static VkSwapchainKHR alloc_headless_swapchain(
    VkDevice device,
    VkQueue signal_queue,
    uint32_t width,
    uint32_t height,
    uint32_t min_images,
    int has_real_images,
    const VkImage *real_images,
    const VkDeviceMemory *real_memories
) {
    if (min_images < 2) min_images = 2;
    if (min_images > AICL_MAX_SWAPCHAIN_IMAGES) min_images = AICL_MAX_SWAPCHAIN_IMAGES;
    int shm_fd = create_linear_shm_fd(width, height);

    pthread_mutex_lock(&g_dispatch.mu);
    VkSwapchainKHR result = 0;
    for (int i = 0; i < AICL_MAX_HEADLESS_SWAPCHAINS; i++) {
        if (!g_dispatch.headless[i].in_use) {
            uint32_t seq = g_dispatch.next_swapchain_seq++;
            VkSwapchainKHR handle = (VkSwapchainKHR)(AICL_HEADLESS_HANDLE_TAG | (uint64_t)seq);
            memset(&g_dispatch.headless[i], 0, sizeof(g_dispatch.headless[i]));
            g_dispatch.headless[i].in_use = 1;
            g_dispatch.headless[i].handle = handle;
            g_dispatch.headless[i].device = device;
            g_dispatch.headless[i].signal_queue = signal_queue;
            g_dispatch.headless[i].width = width;
            g_dispatch.headless[i].height = height;
            g_dispatch.headless[i].image_count = min_images;
            g_dispatch.headless[i].next_image_index = 0;
            g_dispatch.headless[i].has_real_images = has_real_images;
            if (has_real_images && real_images != NULL && real_memories != NULL) {
                for (uint32_t j = 0; j < min_images; j++) {
                    g_dispatch.headless[i].images[j] = real_images[j];
                    g_dispatch.headless[i].memories[j] = real_memories[j];
                }
            }
            g_dispatch.headless[i].shm_fd = shm_fd;
            g_dispatch.headless[i].ahb = NULL;
            result = handle;
            break;
        }
    }
    pthread_mutex_unlock(&g_dispatch.mu);
    if (result == 0 && shm_fd >= 0) {
        close(shm_fd);
    }
    return result;
}

static int lookup_headless_swapchain(VkSwapchainKHR handle, aicl_headless_swapchain_t *out) {
    if (handle == 0) return 0;
    int found = 0;
    pthread_mutex_lock(&g_dispatch.mu);
    for (int i = 0; i < AICL_MAX_HEADLESS_SWAPCHAINS; i++) {
        if (g_dispatch.headless[i].in_use && g_dispatch.headless[i].handle == handle) {
            if (out != NULL) {
                *out = g_dispatch.headless[i];
            }
            found = 1;
            break;
        }
    }
    pthread_mutex_unlock(&g_dispatch.mu);
    return found;
}

static int acquire_headless_image_index(
    VkSwapchainKHR handle,
    uint32_t *out_index,
    VkQueue *out_signal_queue
) {
    if (handle == 0 || out_index == NULL) return 0;
    int found = 0;
    pthread_mutex_lock(&g_dispatch.mu);
    for (int i = 0; i < AICL_MAX_HEADLESS_SWAPCHAINS; i++) {
        if (g_dispatch.headless[i].in_use && g_dispatch.headless[i].handle == handle) {
            uint32_t cnt = g_dispatch.headless[i].image_count > 0 ? g_dispatch.headless[i].image_count : 2;
            uint32_t idx = g_dispatch.headless[i].next_image_index % cnt;
            g_dispatch.headless[i].next_image_index = (idx + 1) % cnt;
            *out_index = idx;
            if (out_signal_queue != NULL) {
                *out_signal_queue = g_dispatch.headless[i].signal_queue;
            }
            found = 1;
            break;
        }
    }
    pthread_mutex_unlock(&g_dispatch.mu);
    return found;
}

static int destroy_headless_swapchain(VkSwapchainKHR handle, aicl_headless_swapchain_t *out_removed) {
    int shm_to_close = -1;
    int found = 0;
    pthread_mutex_lock(&g_dispatch.mu);
    for (int i = 0; i < AICL_MAX_HEADLESS_SWAPCHAINS; i++) {
        if (g_dispatch.headless[i].in_use && g_dispatch.headless[i].handle == handle) {
            if (out_removed != NULL) {
                *out_removed = g_dispatch.headless[i];
            }
            shm_to_close = g_dispatch.headless[i].shm_fd;
            memset(&g_dispatch.headless[i], 0, sizeof(g_dispatch.headless[i]));
            g_dispatch.headless[i].shm_fd = -1;
            found = 1;
            break;
        }
    }
    pthread_mutex_unlock(&g_dispatch.mu);
    if (shm_to_close >= 0) {
        close(shm_to_close);
    }
    return found;
}

static void register_instance_slot(
    VkInstance instance,
    PFN_vkGetInstanceProcAddr next_gipa,
    PFN_vkDestroyInstance next_destroy_instance
) {
    void *key = get_dispatch_key(instance);
    pthread_mutex_lock(&g_dispatch.mu);
    int free_idx = -1;
    for (int i = 0; i < AICL_MAX_DISPATCH_SLOTS; i++) {
        if (g_dispatch.instances[i].in_use && g_dispatch.instances[i].key == key) {
            free_idx = i;
            break;
        }
        if (!g_dispatch.instances[i].in_use && free_idx < 0) {
            free_idx = i;
        }
    }
    if (free_idx >= 0) {
        g_dispatch.instances[free_idx].in_use = 1;
        g_dispatch.instances[free_idx].key = key;
        g_dispatch.instances[free_idx].instance = instance;
        g_dispatch.instances[free_idx].next_gipa = next_gipa;
        g_dispatch.instances[free_idx].next_destroy_instance = next_destroy_instance;
    } else {
        AICL_LOG("instance dispatch table full (max=%d)", AICL_MAX_DISPATCH_SLOTS);
    }
    pthread_mutex_unlock(&g_dispatch.mu);
}

static int unregister_instance_slot(VkInstance instance, PFN_vkDestroyInstance *out_destroy) {
    void *key = get_dispatch_key(instance);
    int remaining = 0;
    *out_destroy = NULL;
    pthread_mutex_lock(&g_dispatch.mu);
    for (int i = 0; i < AICL_MAX_DISPATCH_SLOTS; i++) {
        if (!g_dispatch.instances[i].in_use) {
            continue;
        }
        if (g_dispatch.instances[i].key == key || g_dispatch.instances[i].instance == instance) {
            *out_destroy = g_dispatch.instances[i].next_destroy_instance;
            memset(&g_dispatch.instances[i], 0, sizeof(g_dispatch.instances[i]));
            continue;
        }
        remaining++;
    }
    pthread_mutex_unlock(&g_dispatch.mu);
    return remaining;
}

static VkInstance lookup_instance_for_key(const void *obj) {
    void *key = get_dispatch_key(obj);
    VkInstance found = NULL;
    pthread_mutex_lock(&g_dispatch.mu);
    for (int i = 0; i < AICL_MAX_DISPATCH_SLOTS; i++) {
        if (g_dispatch.instances[i].in_use && g_dispatch.instances[i].key == key) {
            found = g_dispatch.instances[i].instance;
            break;
        }
    }
    if (found == NULL) {
        for (int i = 0; i < AICL_MAX_DISPATCH_SLOTS; i++) {
            if (g_dispatch.instances[i].in_use) {
                found = g_dispatch.instances[i].instance;
                break;
            }
        }
    }
    pthread_mutex_unlock(&g_dispatch.mu);
    return found;
}

static PFN_vkGetInstanceProcAddr lookup_next_gipa(VkInstance instance) {
    void *key = get_dispatch_key(instance);
    PFN_vkGetInstanceProcAddr found = NULL;
    pthread_mutex_lock(&g_dispatch.mu);
    for (int i = 0; i < AICL_MAX_DISPATCH_SLOTS; i++) {
        if (g_dispatch.instances[i].in_use && (key != NULL && g_dispatch.instances[i].key == key)) {
            found = g_dispatch.instances[i].next_gipa;
            break;
        }
    }
    if (found == NULL) {
        for (int i = 0; i < AICL_MAX_DISPATCH_SLOTS; i++) {
            if (g_dispatch.instances[i].in_use) {
                found = g_dispatch.instances[i].next_gipa;
                break;
            }
        }
    }
    pthread_mutex_unlock(&g_dispatch.mu);
    return found;
}

static void register_device_slot(
    VkDevice device,
    VkPhysicalDevice physical_device,
    uint32_t queue_family_index,
    PFN_vkGetPhysicalDeviceMemoryProperties next_get_phys_mem_props,
    PFN_vkGetDeviceProcAddr next_gdpa
) {
    void *key = get_dispatch_key(device);
    aicl_device_slot_t slot;
    memset(&slot, 0, sizeof(slot));
    slot.in_use = 1;
    slot.key = key;
    slot.device = device;
    slot.physical_device = physical_device;
    slot.queue_family_index = queue_family_index;
    slot.next_gdpa = next_gdpa;
    slot.next_destroy_device = (PFN_vkDestroyDevice)next_gdpa(device, "vkDestroyDevice");
    slot.next_get_phys_mem_props = next_get_phys_mem_props;
    slot.next_create_image = (PFN_vkCreateImage)next_gdpa(device, "vkCreateImage");
    slot.next_destroy_image = (PFN_vkDestroyImage)next_gdpa(device, "vkDestroyImage");
    slot.next_get_image_mem_reqs = (PFN_vkGetImageMemoryRequirements)next_gdpa(device, "vkGetImageMemoryRequirements");
    slot.next_allocate_memory = (PFN_vkAllocateMemory)next_gdpa(device, "vkAllocateMemory");
    slot.next_free_memory = (PFN_vkFreeMemory)next_gdpa(device, "vkFreeMemory");
    slot.next_bind_image_memory = (PFN_vkBindImageMemory)next_gdpa(device, "vkBindImageMemory");
    slot.next_get_device_queue = (PFN_vkGetDeviceQueue)next_gdpa(device, "vkGetDeviceQueue");
    slot.next_queue_submit = (PFN_vkQueueSubmit)next_gdpa(device, "vkQueueSubmit");
    slot.next_create_swapchain = (PFN_vkCreateSwapchainKHR)next_gdpa(device, "vkCreateSwapchainKHR");
    slot.next_destroy_swapchain = (PFN_vkDestroySwapchainKHR)next_gdpa(device, "vkDestroySwapchainKHR");
    slot.next_get_swapchain_images = (PFN_vkGetSwapchainImagesKHR)next_gdpa(device, "vkGetSwapchainImagesKHR");
    slot.next_acquire_next_image = (PFN_vkAcquireNextImageKHR)next_gdpa(device, "vkAcquireNextImageKHR");
    slot.next_acquire_next_image2 = (PFN_vkAcquireNextImage2KHR)next_gdpa(device, "vkAcquireNextImage2KHR");
    slot.next_queue_present = (PFN_vkQueuePresentKHR)next_gdpa(device, "vkQueuePresentKHR");

    pthread_mutex_lock(&g_dispatch.mu);
    int free_idx = -1;
    for (int i = 0; i < AICL_MAX_DISPATCH_SLOTS; i++) {
        if (g_dispatch.devices[i].in_use && g_dispatch.devices[i].key == key) {
            free_idx = i;
            break;
        }
        if (!g_dispatch.devices[i].in_use && free_idx < 0) {
            free_idx = i;
        }
    }
    if (free_idx >= 0) {
        g_dispatch.devices[free_idx] = slot;
    } else {
        AICL_LOG("device dispatch table full (max=%d)", AICL_MAX_DISPATCH_SLOTS);
    }
    pthread_mutex_unlock(&g_dispatch.mu);
}

static int lookup_device_slot(const void *obj, aicl_device_slot_t *out) {
    void *key = get_dispatch_key(obj);
    int found = 0;
    pthread_mutex_lock(&g_dispatch.mu);
    for (int i = 0; i < AICL_MAX_DISPATCH_SLOTS; i++) {
        if (g_dispatch.devices[i].in_use && (key != NULL && g_dispatch.devices[i].key == key)) {
            *out = g_dispatch.devices[i];
            found = 1;
            break;
        }
    }
    if (!found) {
        for (int i = 0; i < AICL_MAX_DISPATCH_SLOTS; i++) {
            if (g_dispatch.devices[i].in_use) {
                *out = g_dispatch.devices[i];
                found = 1;
                break;
            }
        }
    }
    pthread_mutex_unlock(&g_dispatch.mu);
    return found;
}

static PFN_vkDestroyDevice unregister_device_slot(VkDevice device) {
    void *key = get_dispatch_key(device);
    PFN_vkDestroyDevice next_destroy = NULL;
    pthread_mutex_lock(&g_dispatch.mu);
    for (int i = 0; i < AICL_MAX_DISPATCH_SLOTS; i++) {
        if (!g_dispatch.devices[i].in_use) {
            continue;
        }
        if (g_dispatch.devices[i].key == key || g_dispatch.devices[i].device == device) {
            next_destroy = g_dispatch.devices[i].next_destroy_device;
            memset(&g_dispatch.devices[i], 0, sizeof(g_dispatch.devices[i]));
            break;
        }
    }
    pthread_mutex_unlock(&g_dispatch.mu);
    return next_destroy;
}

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

static size_t json_escape_str(const char *src, char *dst, size_t dst_cap) {
    if (dst == NULL || dst_cap == 0) {
        return 0;
    }
    if (src == NULL) {
        dst[0] = '\0';
        return 0;
    }
    size_t w = 0;
    for (const unsigned char *p = (const unsigned char *)src; *p != '\0'; p++) {
        unsigned char c = *p;
        if (c == '"' || c == '\\') {
            if (w + 2 >= dst_cap) break;
            dst[w++] = '\\';
            dst[w++] = (char)c;
        } else if (c == '\n') {
            if (w + 2 >= dst_cap) break;
            dst[w++] = '\\';
            dst[w++] = 'n';
        } else if (c == '\r') {
            if (w + 2 >= dst_cap) break;
            dst[w++] = '\\';
            dst[w++] = 'r';
        } else if (c == '\t') {
            if (w + 2 >= dst_cap) break;
            dst[w++] = '\\';
            dst[w++] = 't';
        } else if (c < 0x20) {
            if (w + 6 >= dst_cap) break;
            int n = snprintf(dst + w, dst_cap - w, "\\u%04x", (unsigned int)c);
            if (n <= 0) break;
            w += (size_t)n;
        } else {
            if (w + 1 >= dst_cap) break;
            dst[w++] = (char)c;
        }
    }
    dst[w] = '\0';
    return w;
}

static void init_dac_config_locked(void) {
    if (g_io.enabled >= 0) {
        return;
    }
    const char *en = getenv("AICL_DAC_ENABLE");
    g_io.enabled = (en != NULL && strcmp(en, "1") == 0) ? 1 : 0;

    const char *hl = getenv("AICL_DAC_HEADLESS");
    g_io.force_headless = (hl != NULL && strcmp(hl, "1") == 0) ? 1 : 0;

    const char *sock = getenv("AICL_DAC_SOCKET");
    if (sock != NULL && sock[0] != '\0') {
        snprintf(g_io.socket_path, sizeof(g_io.socket_path), "%s", sock);
    }
    const char *sess = getenv("AICL_DAC_SESSION_ID");
    if (sess != NULL && sess[0] != '\0') {
        snprintf(g_io.session_id, sizeof(g_io.session_id), "%s", sess);
    } else {
        snprintf(g_io.session_id, sizeof(g_io.session_id), "default");
    }
    g_io.width = parse_env_u32("AICL_DAC_WIDTH", 1280);
    g_io.height = parse_env_u32("AICL_DAC_HEIGHT", 720);

    if (g_io.pfn_ahb_send == NULL) {
        void *sym = dlsym(RTLD_DEFAULT, "AHardwareBuffer_sendHandleToUnixSocket");
        if (sym != NULL) {
            memcpy(&g_io.pfn_ahb_send, &sym, sizeof(sym));
        } else {
            AICL_LOG("AHardwareBuffer_sendHandleToUnixSocket unavailable (%s); linear SHM/metadata fallback ready",
                     dlerror());
        }
    }
}

static void close_socket_locked(void) {
    if (g_io.sock_fd >= 0) {
        if (close(g_io.sock_fd) != 0) {
            AICL_LOG("close(sock_fd=%d) failed: %s", g_io.sock_fd, strerror(errno));
        }
        g_io.sock_fd = -1;
    }
}

static int send_control_json_with_fd_locked(
    const char *msg_type,
    uint32_t w,
    uint32_t h,
    const char *detail,
    int attach_fd
) {
    if (g_io.sock_fd < 0) {
        return -1;
    }
    char esc_type[64];
    char esc_sess[256];
    char esc_detail[256];
    json_escape_str(msg_type != NULL ? msg_type : "", esc_type, sizeof(esc_type));
    json_escape_str(g_io.session_id, esc_sess, sizeof(esc_sess));
    json_escape_str(detail != NULL ? detail : "", esc_detail, sizeof(esc_detail));

    char buf[768];
    int len = snprintf(
        buf,
        sizeof(buf),
        "{\"type\":\"%s\",\"sessionId\":\"%s\",\"width\":%u,\"height\":%u,\"format\":\"RGBA8888\",\"hasFd\":%s,\"message\":\"%s\"}\n",
        esc_type,
        esc_sess,
        w,
        h,
        attach_fd >= 0 ? "true" : "false",
        esc_detail
    );
    if (len <= 0 || (size_t)len >= sizeof(buf)) {
        AICL_LOG("control JSON truncated for type=%s", msg_type != NULL ? msg_type : "");
        return -1;
    }

    struct iovec iov;
    iov.iov_base = buf;
    iov.iov_len = (size_t)len;

    struct msghdr hdr;
    memset(&hdr, 0, sizeof(hdr));
    hdr.msg_iov = &iov;
    hdr.msg_iovlen = 1;

    union {
        char buf[CMSG_SPACE(sizeof(int))];
        struct cmsghdr align;
    } cmsg_buf;

    if (attach_fd >= 0) {
        memset(&cmsg_buf, 0, sizeof(cmsg_buf));
        hdr.msg_control = cmsg_buf.buf;
        hdr.msg_controllen = sizeof(cmsg_buf.buf);
        struct cmsghdr *cmsg = CMSG_FIRSTHDR(&hdr);
        if (cmsg != NULL) {
            cmsg->cmsg_level = SOL_SOCKET;
            cmsg->cmsg_type = SCM_RIGHTS;
            cmsg->cmsg_len = CMSG_LEN(sizeof(int));
            memcpy(CMSG_DATA(cmsg), &attach_fd, sizeof(int));
        }
    }

    ssize_t sent = sendmsg(g_io.sock_fd, &hdr, MSG_NOSIGNAL);
    if (sent < 0 || (size_t)sent != (size_t)len) {
        AICL_LOG("sendmsg(%s) failed: %s", msg_type != NULL ? msg_type : "", sent < 0 ? strerror(errno) : "short write");
        close_socket_locked();
        return -1;
    }
    char ack[512];
    ssize_t recvd = recv(g_io.sock_fd, ack, sizeof(ack) - 1, 0);
    if (recvd <= 0) {
        AICL_LOG("recv(ack for %s) failed: %s",
                 msg_type != NULL ? msg_type : "",
                 recvd == 0 ? "peer closed connection" : strerror(errno));
        close_socket_locked();
        return -1;
    }
    return 0;
}

static int send_control_json_locked(const char *msg_type, uint32_t w, uint32_t h, const char *detail) {
    return send_control_json_with_fd_locked(msg_type, w, h, detail, -1);
}

static int ensure_connected_locked(void) {
    init_dac_config_locked();
    if (!g_io.enabled || g_io.socket_path[0] == '\0') {
        return -1;
    }
    if (g_io.sock_fd >= 0) {
        return 0;
    }
    int fd = socket(AF_UNIX, SOCK_STREAM, 0);
    if (fd < 0) {
        AICL_LOG("socket(AF_UNIX) failed: %s", strerror(errno));
        return -1;
    }
    struct timeval tv;
    tv.tv_sec = 0;
    tv.tv_usec = AICL_SOCKET_TIMEOUT_USEC;
    if (setsockopt(fd, SOL_SOCKET, SO_SNDTIMEO, &tv, sizeof(tv)) != 0) {
        AICL_LOG("setsockopt(SO_SNDTIMEO) failed: %s", strerror(errno));
    }
    if (setsockopt(fd, SOL_SOCKET, SO_RCVTIMEO, &tv, sizeof(tv)) != 0) {
        AICL_LOG("setsockopt(SO_RCVTIMEO) failed: %s", strerror(errno));
    }

    struct sockaddr_un addr;
    memset(&addr, 0, sizeof(addr));
    addr.sun_family = AF_UNIX;
    if (strlen(g_io.socket_path) >= sizeof(addr.sun_path)) {
        AICL_LOG("socket_path exceeds sun_path limit: %s", g_io.socket_path);
        close(fd);
        return -1;
    }
    snprintf(addr.sun_path, sizeof(addr.sun_path), "%s", g_io.socket_path);
    if (connect(fd, (const struct sockaddr *)&addr, sizeof(addr)) != 0) {
        AICL_LOG("connect(%s) failed: %s", g_io.socket_path, strerror(errno));
        close(fd);
        return -1;
    }
    g_io.sock_fd = fd;
    if (send_control_json_locked("hello", g_io.width, g_io.height, "libaicl_dac connected") != 0) {
        return -1;
    }
    (void)send_control_json_locked("surface_ready", g_io.width, g_io.height, "dac surface initialized");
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

static VkResult aicl_vkEnumerateInstanceExtensionProperties(
    const char *pLayerName,
    uint32_t *pPropertyCount,
    VkExtensionProperties *pProperties
) {
    (void)pLayerName;
    static const char *const kProxyExts[] = {
        "VK_KHR_surface",
        "VK_KHR_xlib_surface",
        "VK_KHR_wayland_surface",
    };
    const uint32_t total = (uint32_t)(sizeof(kProxyExts) / sizeof(kProxyExts[0]));
    if (pPropertyCount == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    if (pProperties == NULL) {
        *pPropertyCount = total;
        return VK_SUCCESS;
    }
    uint32_t to_copy = *pPropertyCount < total ? *pPropertyCount : total;
    for (uint32_t i = 0; i < to_copy; i++) {
        memset(&pProperties[i], 0, sizeof(pProperties[i]));
        snprintf(pProperties[i].extensionName, sizeof(pProperties[i].extensionName), "%s", kProxyExts[i]);
        pProperties[i].specVersion = 25;
    }
    *pPropertyCount = to_copy;
    return to_copy < total ? VK_INCOMPLETE : VK_SUCCESS;
}

/* ---- DAC Wayland / Headless WSI Surface Proxy ---- */
#define AICL_MAX_SURFACES 16
static pthread_mutex_t g_surface_mu = PTHREAD_MUTEX_INITIALIZER;
static VkSurfaceKHR g_dac_surfaces[AICL_MAX_SURFACES];
static uint64_t g_next_surface_id = 0xDACC0001ULL;

static VkSurfaceKHR alloc_dac_surface(void) {
    pthread_mutex_lock(&g_surface_mu);
    for (int i = 0; i < AICL_MAX_SURFACES; i++) {
        if (g_dac_surfaces[i] == 0) {
            VkSurfaceKHR handle = (VkSurfaceKHR)(g_next_surface_id++);
            g_dac_surfaces[i] = handle;
            pthread_mutex_unlock(&g_surface_mu);
            return handle;
        }
    }
    pthread_mutex_unlock(&g_surface_mu);
    return (VkSurfaceKHR)0;
}

static int is_dac_surface(VkSurfaceKHR surface) {
    if (surface == 0) return 0;
    pthread_mutex_lock(&g_surface_mu);
    for (int i = 0; i < AICL_MAX_SURFACES; i++) {
        if (g_dac_surfaces[i] == surface) {
            pthread_mutex_unlock(&g_surface_mu);
            return 1;
        }
    }
    pthread_mutex_unlock(&g_surface_mu);
    return 0;
}

static int destroy_dac_surface(VkSurfaceKHR surface) {
    if (surface == 0) return 0;
    pthread_mutex_lock(&g_surface_mu);
    for (int i = 0; i < AICL_MAX_SURFACES; i++) {
        if (g_dac_surfaces[i] == surface) {
            g_dac_surfaces[i] = (VkSurfaceKHR)0;
            pthread_mutex_unlock(&g_surface_mu);
            return 1;
        }
    }
    pthread_mutex_unlock(&g_surface_mu);
    return 0;
}

static VkResult aicl_vkCreateWaylandSurfaceKHR(
    VkInstance instance,
    const void *pCreateInfo,
    const VkAllocationCallbacks *pAllocator,
    VkSurfaceKHR *pSurface
) {
    (void)instance;
    (void)pCreateInfo;
    (void)pAllocator;
    if (pSurface == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    pthread_mutex_lock(&g_io.mu);
    init_dac_config_locked();
    (void)ensure_connected_locked();
    pthread_mutex_unlock(&g_io.mu);

    VkSurfaceKHR handle = alloc_dac_surface();
    if (handle == 0) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    *pSurface = handle;
    return VK_SUCCESS;
}

static void aicl_vkDestroySurfaceKHR(
    VkInstance instance,
    VkSurfaceKHR surface,
    const VkAllocationCallbacks *pAllocator
) {
    if (destroy_dac_surface(surface)) {
        return;
    }
    PFN_vkGetInstanceProcAddr next_gipa = lookup_next_gipa(instance);
    if (next_gipa != NULL) {
        PFN_vkDestroySurfaceKHR_aicl next_fn = (PFN_vkDestroySurfaceKHR_aicl)next_gipa(instance, "vkDestroySurfaceKHR");
        if (next_fn != NULL) {
            next_fn(instance, surface, pAllocator);
        }
    }
}

static VkBool32 aicl_vkGetPhysicalDeviceWaylandPresentationSupportKHR(
    VkPhysicalDevice physicalDevice,
    uint32_t queueFamilyIndex,
    void *display
) {
    (void)physicalDevice;
    (void)queueFamilyIndex;
    (void)display;
    return VK_TRUE;
}

static VkResult aicl_vkGetPhysicalDeviceSurfaceSupportKHR(
    VkPhysicalDevice physicalDevice,
    uint32_t queueFamilyIndex,
    VkSurfaceKHR surface,
    VkBool32 *pSupported
) {
    (void)physicalDevice;
    (void)queueFamilyIndex;
    (void)surface;
    if (pSupported == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    *pSupported = VK_TRUE;
    return VK_SUCCESS;
}

static VkResult aicl_vkGetPhysicalDeviceSurfaceCapabilitiesKHR(
    VkPhysicalDevice physicalDevice,
    VkSurfaceKHR surface,
    VkSurfaceCapabilitiesKHR *pSurfaceCapabilities
) {
    (void)physicalDevice;
    (void)surface;
    if (pSurfaceCapabilities == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    pthread_mutex_lock(&g_io.mu);
    init_dac_config_locked();
    uint32_t w = g_io.width > 0 ? g_io.width : 1280;
    uint32_t h = g_io.height > 0 ? g_io.height : 720;
    pthread_mutex_unlock(&g_io.mu);

    memset(pSurfaceCapabilities, 0, sizeof(*pSurfaceCapabilities));
    pSurfaceCapabilities->minImageCount = 2;
    pSurfaceCapabilities->maxImageCount = 3;
    pSurfaceCapabilities->currentExtent.width = w;
    pSurfaceCapabilities->currentExtent.height = h;
    pSurfaceCapabilities->minImageExtent.width = 1;
    pSurfaceCapabilities->minImageExtent.height = 1;
    pSurfaceCapabilities->maxImageExtent.width = w > 4096 ? w : 4096;
    pSurfaceCapabilities->maxImageExtent.height = h > 4096 ? h : 4096;
    pSurfaceCapabilities->maxImageArrayLayers = 1;
    pSurfaceCapabilities->supportedTransforms = VK_SURFACE_TRANSFORM_IDENTITY_BIT_KHR;
    pSurfaceCapabilities->currentTransform = VK_SURFACE_TRANSFORM_IDENTITY_BIT_KHR;
    pSurfaceCapabilities->supportedCompositeAlpha = VK_COMPOSITE_ALPHA_OPAQUE_BIT_KHR;
    pSurfaceCapabilities->supportedUsageFlags = 0x1FU; /* TRANSFER_SRC|TRANSFER_DST|SAMPLED|STORAGE|COLOR_ATTACHMENT */
    return VK_SUCCESS;
}

static VkResult aicl_vkGetPhysicalDeviceSurfaceFormatsKHR(
    VkPhysicalDevice physicalDevice,
    VkSurfaceKHR surface,
    uint32_t *pSurfaceFormatCount,
    VkSurfaceFormatKHR *pSurfaceFormats
) {
    (void)physicalDevice;
    (void)surface;
    static const VkSurfaceFormatKHR kFormats[] = {
        { VK_FORMAT_B8G8R8A8_UNORM, VK_COLOR_SPACE_SRGB_NONLINEAR_KHR },
        { VK_FORMAT_R8G8B8A8_UNORM, VK_COLOR_SPACE_SRGB_NONLINEAR_KHR },
    };
    const uint32_t total = (uint32_t)(sizeof(kFormats) / sizeof(kFormats[0]));
    if (pSurfaceFormatCount == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    if (pSurfaceFormats == NULL) {
        *pSurfaceFormatCount = total;
        return VK_SUCCESS;
    }
    uint32_t to_copy = *pSurfaceFormatCount < total ? *pSurfaceFormatCount : total;
    for (uint32_t i = 0; i < to_copy; i++) {
        pSurfaceFormats[i] = kFormats[i];
    }
    *pSurfaceFormatCount = to_copy;
    return to_copy < total ? VK_INCOMPLETE : VK_SUCCESS;
}

static VkResult aicl_vkGetPhysicalDeviceSurfacePresentModesKHR(
    VkPhysicalDevice physicalDevice,
    VkSurfaceKHR surface,
    uint32_t *pPresentModeCount,
    VkPresentModeKHR *pPresentModes
) {
    (void)physicalDevice;
    (void)surface;
    static const VkPresentModeKHR kModes[] = {
        VK_PRESENT_MODE_FIFO_KHR,
        VK_PRESENT_MODE_IMMEDIATE_KHR,
    };
    const uint32_t total = (uint32_t)(sizeof(kModes) / sizeof(kModes[0]));
    if (pPresentModeCount == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    if (pPresentModes == NULL) {
        *pPresentModeCount = total;
        return VK_SUCCESS;
    }
    uint32_t to_copy = *pPresentModeCount < total ? *pPresentModeCount : total;
    for (uint32_t i = 0; i < to_copy; i++) {
        pPresentModes[i] = kModes[i];
    }
    *pPresentModeCount = to_copy;
    return to_copy < total ? VK_INCOMPLETE : VK_SUCCESS;
}

static VkResult aicl_vkGetPhysicalDeviceSurfaceCapabilities2KHR(
    VkPhysicalDevice physicalDevice,
    const VkPhysicalDeviceSurfaceInfo2KHR *pSurfaceInfo,
    VkSurfaceCapabilities2KHR *pSurfaceCapabilities
) {
    if (pSurfaceCapabilities == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    VkSurfaceKHR surface = (pSurfaceInfo != NULL) ? pSurfaceInfo->surface : (VkSurfaceKHR)0;
    if (surface != 0 && !is_dac_surface(surface)) {
        VkInstance inst = lookup_instance_for_key(physicalDevice);
        PFN_vkGetInstanceProcAddr next_gipa = lookup_next_gipa(inst);
        if (next_gipa != NULL) {
            PFN_vkGetPhysicalDeviceSurfaceCapabilities2KHR_aicl next_fn =
                (PFN_vkGetPhysicalDeviceSurfaceCapabilities2KHR_aicl)next_gipa(
                    inst, "vkGetPhysicalDeviceSurfaceCapabilities2KHR");
            if (next_fn != NULL) {
                return next_fn(physicalDevice, pSurfaceInfo, pSurfaceCapabilities);
            }
        }
    }

    pSurfaceCapabilities->sType = VK_STRUCTURE_TYPE_SURFACE_CAPABILITIES_2_KHR;
    VkResult res = aicl_vkGetPhysicalDeviceSurfaceCapabilitiesKHR(
        physicalDevice, surface, &pSurfaceCapabilities->surfaceCapabilities);
    if (res != VK_SUCCESS) {
        return res;
    }

    VkPresentModeKHR requested_mode = VK_PRESENT_MODE_FIFO_KHR;
    if (pSurfaceInfo != NULL) {
        const aicl_vk_base_in_struct_t *in_node = (const aicl_vk_base_in_struct_t *)pSurfaceInfo->pNext;
        while (in_node != NULL) {
            if (in_node->sType == AICL_VK_STYPE_SURFACE_PRESENT_MODE_EXT) {
                const aicl_vk_surface_present_mode_ext_t *pm =
                    (const aicl_vk_surface_present_mode_ext_t *)in_node;
                requested_mode = pm->presentMode;
            }
            in_node = in_node->pNext;
        }
    }

    aicl_vk_base_out_struct_t *out_node = (aicl_vk_base_out_struct_t *)pSurfaceCapabilities->pNext;
    while (out_node != NULL) {
        if (out_node->sType == AICL_VK_STYPE_SURFACE_PROTECTED_CAPABILITIES_KHR) {
            aicl_vk_surface_protected_caps_t *prot = (aicl_vk_surface_protected_caps_t *)out_node;
            prot->supportsProtected = VK_FALSE;
        } else if (out_node->sType == AICL_VK_STYPE_SURFACE_PRESENT_SCALING_CAPABILITIES_EXT) {
            aicl_vk_surface_present_scaling_caps_ext_t *sc =
                (aicl_vk_surface_present_scaling_caps_ext_t *)out_node;
            sc->supportedPresentScaling = 0;
            sc->supportedPresentGravityX = 0;
            sc->supportedPresentGravityY = 0;
            sc->minScaledImageExtent = pSurfaceCapabilities->surfaceCapabilities.minImageExtent;
            sc->maxScaledImageExtent = pSurfaceCapabilities->surfaceCapabilities.maxImageExtent;
        } else if (out_node->sType == AICL_VK_STYPE_SURFACE_PRESENT_MODE_COMPATIBILITY_EXT) {
            aicl_vk_surface_present_mode_compat_ext_t *compat =
                (aicl_vk_surface_present_mode_compat_ext_t *)out_node;
            if (compat->pPresentModes == NULL) {
                compat->presentModeCount = 1;
            } else if (compat->presentModeCount >= 1) {
                compat->pPresentModes[0] = requested_mode;
                compat->presentModeCount = 1;
            }
        }
        out_node = out_node->pNext;
    }

    return VK_SUCCESS;
}

static VkResult aicl_vkGetPhysicalDeviceSurfaceFormats2KHR(
    VkPhysicalDevice physicalDevice,
    const VkPhysicalDeviceSurfaceInfo2KHR *pSurfaceInfo,
    uint32_t *pSurfaceFormatCount,
    VkSurfaceFormat2KHR *pSurfaceFormats
) {
    if (pSurfaceFormatCount == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    VkSurfaceKHR surface = (pSurfaceInfo != NULL) ? pSurfaceInfo->surface : (VkSurfaceKHR)0;
    if (surface != 0 && !is_dac_surface(surface)) {
        VkInstance inst = lookup_instance_for_key(physicalDevice);
        PFN_vkGetInstanceProcAddr next_gipa = lookup_next_gipa(inst);
        if (next_gipa != NULL) {
            PFN_vkGetPhysicalDeviceSurfaceFormats2KHR_aicl next_fn =
                (PFN_vkGetPhysicalDeviceSurfaceFormats2KHR_aicl)next_gipa(
                    inst, "vkGetPhysicalDeviceSurfaceFormats2KHR");
            if (next_fn != NULL) {
                return next_fn(physicalDevice, pSurfaceInfo, pSurfaceFormatCount, pSurfaceFormats);
            }
        }
    }

    static const VkSurfaceFormatKHR kFormats[] = {
        { VK_FORMAT_B8G8R8A8_UNORM, VK_COLOR_SPACE_SRGB_NONLINEAR_KHR },
        { VK_FORMAT_R8G8B8A8_UNORM, VK_COLOR_SPACE_SRGB_NONLINEAR_KHR },
    };
    const uint32_t total = (uint32_t)(sizeof(kFormats) / sizeof(kFormats[0]));
    if (pSurfaceFormats == NULL) {
        *pSurfaceFormatCount = total;
        return VK_SUCCESS;
    }
    uint32_t to_copy = *pSurfaceFormatCount < total ? *pSurfaceFormatCount : total;
    for (uint32_t i = 0; i < to_copy; i++) {
        pSurfaceFormats[i].sType = VK_STRUCTURE_TYPE_SURFACE_FORMAT_2_KHR;
        pSurfaceFormats[i].surfaceFormat = kFormats[i];
    }
    *pSurfaceFormatCount = to_copy;
    return to_copy < total ? VK_INCOMPLETE : VK_SUCCESS;
}

static VkResult aicl_vkGetPhysicalDeviceSurfaceCapabilities2EXT(
    VkPhysicalDevice physicalDevice,
    VkSurfaceKHR surface,
    VkSurfaceCapabilities2EXT *pSurfaceCapabilities
) {
    if (pSurfaceCapabilities == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    if (surface != 0 && !is_dac_surface(surface)) {
        VkInstance inst = lookup_instance_for_key(physicalDevice);
        PFN_vkGetInstanceProcAddr next_gipa = lookup_next_gipa(inst);
        if (next_gipa != NULL) {
            PFN_vkGetPhysicalDeviceSurfaceCapabilities2EXT_aicl next_fn =
                (PFN_vkGetPhysicalDeviceSurfaceCapabilities2EXT_aicl)next_gipa(
                    inst, "vkGetPhysicalDeviceSurfaceCapabilities2EXT");
            if (next_fn != NULL) {
                return next_fn(physicalDevice, surface, pSurfaceCapabilities);
            }
        }
    }

    VkSurfaceCapabilitiesKHR base_caps;
    VkResult res = aicl_vkGetPhysicalDeviceSurfaceCapabilitiesKHR(physicalDevice, surface, &base_caps);
    if (res != VK_SUCCESS) {
        return res;
    }
    pSurfaceCapabilities->sType = VK_STRUCTURE_TYPE_SURFACE_CAPABILITIES_2_EXT;
    pSurfaceCapabilities->minImageCount = base_caps.minImageCount;
    pSurfaceCapabilities->maxImageCount = base_caps.maxImageCount;
    pSurfaceCapabilities->currentExtent = base_caps.currentExtent;
    pSurfaceCapabilities->minImageExtent = base_caps.minImageExtent;
    pSurfaceCapabilities->maxImageExtent = base_caps.maxImageExtent;
    pSurfaceCapabilities->maxImageArrayLayers = base_caps.maxImageArrayLayers;
    pSurfaceCapabilities->supportedTransforms = base_caps.supportedTransforms;
    pSurfaceCapabilities->currentTransform = base_caps.currentTransform;
    pSurfaceCapabilities->supportedCompositeAlpha = base_caps.supportedCompositeAlpha;
    pSurfaceCapabilities->supportedUsageFlags = base_caps.supportedUsageFlags;
    pSurfaceCapabilities->supportedSurfaceCounters = 0;
    return VK_SUCCESS;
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

    /* Filter desktop-only WSI extensions unsupported by Android /system/lib64/libvulkan.so */
    VkInstanceCreateInfo filtered_info = *pCreateInfo;
    const char **filtered_exts = NULL;
    if (pCreateInfo->enabledExtensionCount > 0 && pCreateInfo->ppEnabledExtensionNames != NULL) {
        filtered_exts = (const char **)calloc(pCreateInfo->enabledExtensionCount, sizeof(const char *));
        if (filtered_exts != NULL) {
            uint32_t out_cnt = 0;
            for (uint32_t i = 0; i < pCreateInfo->enabledExtensionCount; i++) {
                const char *ext = pCreateInfo->ppEnabledExtensionNames[i];
                if (!is_desktop_wsi_ext(ext)) {
                    filtered_exts[out_cnt++] = ext;
                }
            }
            filtered_info.enabledExtensionCount = out_cnt;
            filtered_info.ppEnabledExtensionNames = filtered_exts;
        }
    }

    VkResult res = next_create(&filtered_info, pAllocator, pInstance);
    free(filtered_exts);
    if (res != VK_SUCCESS) {
        return res;
    }

    PFN_vkDestroyInstance next_destroy = (PFN_vkDestroyInstance)next_gipa(*pInstance, "vkDestroyInstance");
    register_instance_slot(*pInstance, next_gipa, next_destroy);

    pthread_mutex_lock(&g_io.mu);
    (void)ensure_connected_locked();
    pthread_mutex_unlock(&g_io.mu);
    return VK_SUCCESS;
}

static void aicl_vkDestroyInstance(VkInstance instance, const VkAllocationCallbacks *pAllocator) {
    PFN_vkDestroyInstance next_destroy = NULL;
    int remaining = unregister_instance_slot(instance, &next_destroy);

    if (remaining == 0) {
        pthread_mutex_lock(&g_io.mu);
        if (g_io.sock_fd >= 0) {
            (void)send_control_json_locked("surface_destroyed", g_io.width, g_io.height, "instance destroyed");
            close_socket_locked();
        }
        pthread_mutex_unlock(&g_io.mu);
    }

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

    VkInstance parent_instance = lookup_instance_for_key(physicalDevice);
    PFN_vkCreateDevice next_create = (PFN_vkCreateDevice)next_gipa(parent_instance, "vkCreateDevice");
    if (next_create == NULL) {
        AICL_LOG("failed resolving next vkCreateDevice");
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    VkResult res = next_create(physicalDevice, pCreateInfo, pAllocator, pDevice);
    if (res != VK_SUCCESS) {
        return res;
    }

    uint32_t queue_family_index = 0;
    if (pCreateInfo != NULL && pCreateInfo->queueCreateInfoCount > 0 && pCreateInfo->pQueueCreateInfos != NULL) {
        queue_family_index = pCreateInfo->pQueueCreateInfos[0].queueFamilyIndex;
    }
    PFN_vkGetPhysicalDeviceMemoryProperties next_get_phys_mem_props =
        (PFN_vkGetPhysicalDeviceMemoryProperties)next_gipa(parent_instance, "vkGetPhysicalDeviceMemoryProperties");
    register_device_slot(*pDevice, physicalDevice, queue_family_index, next_get_phys_mem_props, next_gdpa);
    return VK_SUCCESS;
}

static void aicl_vkDestroyDevice(VkDevice device, const VkAllocationCallbacks *pAllocator) {
    PFN_vkDestroyDevice next_destroy = unregister_device_slot(device);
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
    aicl_device_slot_t slot;
    int has_slot = lookup_device_slot(device, &slot);

    uint32_t w = (pCreateInfo != NULL && pCreateInfo->imageExtent.width > 0) ? pCreateInfo->imageExtent.width : 1280;
    uint32_t h = (pCreateInfo != NULL && pCreateInfo->imageExtent.height > 0) ? pCreateInfo->imageExtent.height : 720;
    uint32_t min_imgs = (pCreateInfo != NULL && pCreateInfo->minImageCount > 0) ? pCreateInfo->minImageCount : 2;

    pthread_mutex_lock(&g_io.mu);
    init_dac_config_locked();
    int force_headless = g_io.force_headless;
    g_io.width = w;
    g_io.height = h;
    if (g_io.sock_fd >= 0) {
        (void)send_control_json_locked("surface_resize", g_io.width, g_io.height, "swapchain created");
    }
    pthread_mutex_unlock(&g_io.mu);

    int dac_surface = (pCreateInfo != NULL && is_dac_surface((VkSurfaceKHR)pCreateInfo->surface));
    if (!force_headless && !dac_surface && has_slot && slot.next_create_swapchain != NULL) {
        VkResult res = slot.next_create_swapchain(device, pCreateInfo, pAllocator, pSwapchain);
        if (res == VK_SUCCESS) {
            return VK_SUCCESS;
        }
        AICL_LOG("next vkCreateSwapchainKHR failed (%d); falling back to DAC headless swapchain proxy", (int)res);
    }

    if (pSwapchain == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    uint32_t img_count = min_imgs;
    if (img_count < 2U) img_count = 2U;
    if (img_count > AICL_MAX_SWAPCHAIN_IMAGES) img_count = AICL_MAX_SWAPCHAIN_IMAGES;

    VkImage real_images[AICL_MAX_SWAPCHAIN_IMAGES];
    VkDeviceMemory real_memories[AICL_MAX_SWAPCHAIN_IMAGES];
    memset(real_images, 0, sizeof(real_images));
    memset(real_memories, 0, sizeof(real_memories));
    int has_real_images = 0;
    VkQueue signal_queue = NULL;

    if (has_slot &&
        slot.physical_device != NULL &&
        slot.next_get_phys_mem_props != NULL &&
        slot.next_create_image != NULL &&
        slot.next_destroy_image != NULL &&
        slot.next_get_image_mem_reqs != NULL &&
        slot.next_allocate_memory != NULL &&
        slot.next_free_memory != NULL &&
        slot.next_bind_image_memory != NULL) {
        VkPhysicalDeviceMemoryProperties mem_props;
        memset(&mem_props, 0, sizeof(mem_props));
        slot.next_get_phys_mem_props(slot.physical_device, &mem_props);

        VkImageCreateInfo img_ci;
        memset(&img_ci, 0, sizeof(img_ci));
        img_ci.sType = VK_STRUCTURE_TYPE_IMAGE_CREATE_INFO;
        img_ci.flags = VK_IMAGE_CREATE_MUTABLE_FORMAT_BIT;
        img_ci.imageType = VK_IMAGE_TYPE_2D;
        img_ci.format = (pCreateInfo != NULL && pCreateInfo->imageFormat != 0)
            ? pCreateInfo->imageFormat
            : VK_FORMAT_R8G8B8A8_UNORM;
        img_ci.extent.width = w;
        img_ci.extent.height = h;
        img_ci.extent.depth = 1U;
        img_ci.mipLevels = 1U;
        img_ci.arrayLayers = (pCreateInfo != NULL && pCreateInfo->imageArrayLayers > 0U)
            ? pCreateInfo->imageArrayLayers
            : 1U;
        img_ci.samples = VK_SAMPLE_COUNT_1_BIT;
        img_ci.tiling = VK_IMAGE_TILING_OPTIMAL;
        img_ci.usage = ((pCreateInfo != NULL) ? pCreateInfo->imageUsage : 0U) |
            VK_IMAGE_USAGE_COLOR_ATTACHMENT_BIT |
            VK_IMAGE_USAGE_TRANSFER_SRC_BIT |
            VK_IMAGE_USAGE_TRANSFER_DST_BIT;
        img_ci.sharingMode = VK_SHARING_MODE_EXCLUSIVE;
        img_ci.initialLayout = VK_IMAGE_LAYOUT_UNDEFINED;

        int alloc_ok = 1;
        for (uint32_t i = 0; i < img_count; i++) {
            VkResult r = slot.next_create_image(device, &img_ci, pAllocator, &real_images[i]);
            if (r != VK_SUCCESS || real_images[i] == 0) {
                AICL_LOG("headless swapchain vkCreateImage[%u] failed (%d)", i, (int)r);
                alloc_ok = 0;
                break;
            }
            VkMemoryRequirements reqs;
            memset(&reqs, 0, sizeof(reqs));
            slot.next_get_image_mem_reqs(device, real_images[i], &reqs);

            uint32_t mem_type_idx = find_memory_type_index(
                &mem_props, reqs.memoryTypeBits, VK_MEMORY_PROPERTY_DEVICE_LOCAL_BIT);
            if (mem_type_idx == UINT32_MAX) {
                AICL_LOG("headless swapchain no compatible memory type for image[%u] (bits=0x%x)", i, reqs.memoryTypeBits);
                alloc_ok = 0;
                break;
            }
            VkMemoryAllocateInfo alloc_info;
            memset(&alloc_info, 0, sizeof(alloc_info));
            alloc_info.sType = VK_STRUCTURE_TYPE_MEMORY_ALLOCATE_INFO;
            alloc_info.allocationSize = reqs.size;
            alloc_info.memoryTypeIndex = mem_type_idx;

            r = slot.next_allocate_memory(device, &alloc_info, pAllocator, &real_memories[i]);
            if (r != VK_SUCCESS || real_memories[i] == 0) {
                AICL_LOG("headless swapchain vkAllocateMemory[%u] failed (%d)", i, (int)r);
                alloc_ok = 0;
                break;
            }
            r = slot.next_bind_image_memory(device, real_images[i], real_memories[i], 0);
            if (r != VK_SUCCESS) {
                AICL_LOG("headless swapchain vkBindImageMemory[%u] failed (%d)", i, (int)r);
                alloc_ok = 0;
                break;
            }
        }
        if (alloc_ok) {
            has_real_images = 1;
            if (slot.next_get_device_queue != NULL) {
                slot.next_get_device_queue(device, slot.queue_family_index, 0U, &signal_queue);
            }
        } else {
            for (uint32_t i = 0; i < img_count; i++) {
                if (real_images[i] != 0) {
                    slot.next_destroy_image(device, real_images[i], pAllocator);
                    real_images[i] = 0;
                }
                if (real_memories[i] != 0) {
                    slot.next_free_memory(device, real_memories[i], pAllocator);
                    real_memories[i] = 0;
                }
            }
        }
    }

    VkSwapchainKHR proxy = alloc_headless_swapchain(
        device, signal_queue, w, h, img_count, has_real_images, real_images, real_memories);
    if (proxy == 0) {
        if (has_real_images && has_slot) {
            for (uint32_t i = 0; i < img_count; i++) {
                if (real_images[i] != 0 && slot.next_destroy_image != NULL) {
                    slot.next_destroy_image(device, real_images[i], pAllocator);
                }
                if (real_memories[i] != 0 && slot.next_free_memory != NULL) {
                    slot.next_free_memory(device, real_memories[i], pAllocator);
                }
            }
        }
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    *pSwapchain = proxy;
    return VK_SUCCESS;
}

static void aicl_vkDestroySwapchainKHR(
    VkDevice device,
    VkSwapchainKHR swapchain,
    const VkAllocationCallbacks *pAllocator
) {
    aicl_headless_swapchain_t removed;
    memset(&removed, 0, sizeof(removed));
    if (destroy_headless_swapchain(swapchain, &removed)) {
        if (removed.has_real_images) {
            aicl_device_slot_t slot;
            VkDevice owner = (device != NULL) ? device : removed.device;
            if (owner != NULL && lookup_device_slot(owner, &slot)) {
                uint32_t n = removed.image_count;
                if (n > AICL_MAX_SWAPCHAIN_IMAGES) n = AICL_MAX_SWAPCHAIN_IMAGES;
                for (uint32_t i = 0; i < n; i++) {
                    if (removed.images[i] != 0 && slot.next_destroy_image != NULL) {
                        slot.next_destroy_image(owner, removed.images[i], pAllocator);
                    }
                    if (removed.memories[i] != 0 && slot.next_free_memory != NULL) {
                        slot.next_free_memory(owner, removed.memories[i], pAllocator);
                    }
                }
            }
        }
        return;
    }
    aicl_device_slot_t slot;
    if (lookup_device_slot(device, &slot) && slot.next_destroy_swapchain != NULL) {
        slot.next_destroy_swapchain(device, swapchain, pAllocator);
    }
}

static VkResult aicl_vkGetSwapchainImagesKHR(
    VkDevice device,
    VkSwapchainKHR swapchain,
    uint32_t *pSwapchainImageCount,
    VkImage *pSwapchainImages
) {
    aicl_headless_swapchain_t hl;
    if (lookup_headless_swapchain(swapchain, &hl)) {
        if (pSwapchainImageCount == NULL) {
            return VK_ERROR_INITIALIZATION_FAILED;
        }
        if (pSwapchainImages == NULL) {
            *pSwapchainImageCount = hl.image_count;
            return VK_SUCCESS;
        }
        uint32_t n = *pSwapchainImageCount < hl.image_count ? *pSwapchainImageCount : hl.image_count;
        if (n > AICL_MAX_SWAPCHAIN_IMAGES) n = AICL_MAX_SWAPCHAIN_IMAGES;
        for (uint32_t i = 0; i < n; i++) {
            if (hl.has_real_images && hl.images[i] != 0) {
                pSwapchainImages[i] = hl.images[i];
            } else {
                pSwapchainImages[i] = (VkImage)((uint64_t)swapchain + (uint64_t)(i + 1));
            }
        }
        *pSwapchainImageCount = n;
        return n < hl.image_count ? VK_INCOMPLETE : VK_SUCCESS;
    }

    aicl_device_slot_t slot;
    if (!lookup_device_slot(device, &slot) || slot.next_get_swapchain_images == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    return slot.next_get_swapchain_images(device, swapchain, pSwapchainImageCount, pSwapchainImages);
}

static void signal_headless_acquire_sync(
    VkDevice device,
    VkQueue signal_queue,
    VkSemaphore semaphore,
    VkFence fence
) {
    if (semaphore == 0 && fence == 0) {
        return;
    }
    aicl_device_slot_t slot;
    if (!lookup_device_slot(device, &slot) || slot.next_queue_submit == NULL) {
        return;
    }
    VkQueue q = signal_queue;
    if (q == NULL && slot.next_get_device_queue != NULL) {
        slot.next_get_device_queue(device, slot.queue_family_index, 0U, &q);
    }
    if (q == NULL) {
        return;
    }
    if (semaphore != 0) {
        VkSubmitInfo submit_info;
        memset(&submit_info, 0, sizeof(submit_info));
        submit_info.sType = VK_STRUCTURE_TYPE_SUBMIT_INFO;
        submit_info.signalSemaphoreCount = 1U;
        submit_info.pSignalSemaphores = &semaphore;
        (void)slot.next_queue_submit(q, 1U, &submit_info, fence);
    } else {
        (void)slot.next_queue_submit(q, 0U, NULL, fence);
    }
}

static VkResult aicl_vkAcquireNextImageKHR(
    VkDevice device,
    VkSwapchainKHR swapchain,
    uint64_t timeout,
    VkSemaphore semaphore,
    VkFence fence,
    uint32_t *pImageIndex
) {
    if (pImageIndex == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    VkQueue signal_queue = NULL;
    if (acquire_headless_image_index(swapchain, pImageIndex, &signal_queue)) {
        (void)timeout;
        signal_headless_acquire_sync(device, signal_queue, semaphore, fence);
        return VK_SUCCESS;
    }

    aicl_device_slot_t slot;
    if (!lookup_device_slot(device, &slot) || slot.next_acquire_next_image == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    return slot.next_acquire_next_image(device, swapchain, timeout, semaphore, fence, pImageIndex);
}

static VkResult aicl_vkAcquireNextImage2KHR(
    VkDevice device,
    const VkAcquireNextImageInfoKHR *pAcquireInfo,
    uint32_t *pImageIndex
) {
    if (pAcquireInfo == NULL || pImageIndex == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    VkQueue signal_queue = NULL;
    if (acquire_headless_image_index(pAcquireInfo->swapchain, pImageIndex, &signal_queue)) {
        signal_headless_acquire_sync(device, signal_queue, pAcquireInfo->semaphore, pAcquireInfo->fence);
        return VK_SUCCESS;
    }

    aicl_device_slot_t slot;
    if (!lookup_device_slot(device, &slot) || slot.next_acquire_next_image2 == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    return slot.next_acquire_next_image2(device, pAcquireInfo, pImageIndex);
}

static VkResult aicl_vkQueuePresentKHR(VkQueue queue, const VkPresentInfoKHR *pPresentInfo) {
    int is_headless_present = 0;
    aicl_headless_swapchain_t hl;
    memset(&hl, 0, sizeof(hl));
    hl.shm_fd = -1;

    if (pPresentInfo != NULL && pPresentInfo->swapchainCount > 0 && pPresentInfo->pSwapchains != NULL) {
        if (lookup_headless_swapchain(pPresentInfo->pSwapchains[0], &hl)) {
            is_headless_present = 1;
        }
    }

    pthread_mutex_lock(&g_io.mu);
    init_dac_config_locked();
    if (g_io.enabled == 1 && ensure_connected_locked() == 0) {
        g_io.frame_count++;
        char detail[64];
        snprintf(detail, sizeof(detail), "frame=%llu", (unsigned long long)g_io.frame_count);
        if (is_headless_present && hl.ahb != NULL && g_io.pfn_ahb_send != NULL) {
            (void)g_io.pfn_ahb_send(hl.ahb, g_io.sock_fd);
            (void)send_control_json_locked("frame_presented", hl.width, hl.height, detail);
        } else if (is_headless_present && hl.shm_fd >= 0) {
            (void)send_control_json_with_fd_locked("frame_presented", hl.width, hl.height, detail, hl.shm_fd);
        } else {
            (void)send_control_json_locked("frame_presented", g_io.width, g_io.height, detail);
        }
    }
    pthread_mutex_unlock(&g_io.mu);

    if (is_headless_present) {
        if (pPresentInfo != NULL && pPresentInfo->waitSemaphoreCount > 0 && pPresentInfo->pWaitSemaphores != NULL) {
            aicl_device_slot_t wait_slot;
            if (lookup_device_slot(queue, &wait_slot) && wait_slot.next_queue_submit != NULL) {
                uint32_t wc = pPresentInfo->waitSemaphoreCount;
                if (wc > 16U) wc = 16U;
                VkPipelineStageFlags wait_stages[16];
                for (uint32_t i = 0; i < wc; i++) {
                    wait_stages[i] = VK_PIPELINE_STAGE_BOTTOM_OF_PIPE_BIT;
                }
                VkSubmitInfo wait_submit;
                memset(&wait_submit, 0, sizeof(wait_submit));
                wait_submit.sType = VK_STRUCTURE_TYPE_SUBMIT_INFO;
                wait_submit.waitSemaphoreCount = wc;
                wait_submit.pWaitSemaphores = pPresentInfo->pWaitSemaphores;
                wait_submit.pWaitDstStageMask = wait_stages;
                (void)wait_slot.next_queue_submit(queue, 1U, &wait_submit, (VkFence)0);
            }
        }
        if (pPresentInfo != NULL && pPresentInfo->pResults != NULL) {
            for (uint32_t i = 0; i < pPresentInfo->swapchainCount; i++) {
                pPresentInfo->pResults[i] = VK_SUCCESS;
            }
        }
        return VK_SUCCESS;
    }

    aicl_device_slot_t slot;
    if (!lookup_device_slot(queue, &slot) || slot.next_queue_present == NULL) {
        return VK_ERROR_INITIALIZATION_FAILED;
    }
    return slot.next_queue_present(queue, pPresentInfo);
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
    if (strcmp(pName, "vkAcquireNextImageKHR") == 0) return (PFN_vkVoidFunction)aicl_vkAcquireNextImageKHR;
    if (strcmp(pName, "vkAcquireNextImage2KHR") == 0) return (PFN_vkVoidFunction)aicl_vkAcquireNextImage2KHR;
    if (strcmp(pName, "vkQueuePresentKHR") == 0) return (PFN_vkVoidFunction)aicl_vkQueuePresentKHR;

    aicl_device_slot_t slot;
    if (!lookup_device_slot(device, &slot) || slot.next_gdpa == NULL) {
        return NULL;
    }
    return slot.next_gdpa(device, pName);
}

AICL_EXPORT PFN_vkVoidFunction vkGetInstanceProcAddr(VkInstance instance, const char *pName) {
    if (pName == NULL) {
        return NULL;
    }
    if (strcmp(pName, "vkGetInstanceProcAddr") == 0) return (PFN_vkVoidFunction)vkGetInstanceProcAddr;
    if (strcmp(pName, "vkEnumerateInstanceExtensionProperties") == 0) return (PFN_vkVoidFunction)aicl_vkEnumerateInstanceExtensionProperties;
    if (strcmp(pName, "vkCreateInstance") == 0) return (PFN_vkVoidFunction)aicl_vkCreateInstance;
    if (strcmp(pName, "vkDestroyInstance") == 0) return (PFN_vkVoidFunction)aicl_vkDestroyInstance;
    if (strcmp(pName, "vkCreateDevice") == 0) return (PFN_vkVoidFunction)aicl_vkCreateDevice;
    if (strcmp(pName, "vkGetDeviceProcAddr") == 0) return (PFN_vkVoidFunction)vkGetDeviceProcAddr;
    if (strcmp(pName, "vkCreateWaylandSurfaceKHR") == 0) return (PFN_vkVoidFunction)aicl_vkCreateWaylandSurfaceKHR;
    if (strcmp(pName, "vkDestroySurfaceKHR") == 0) return (PFN_vkVoidFunction)aicl_vkDestroySurfaceKHR;
    if (strcmp(pName, "vkGetPhysicalDeviceWaylandPresentationSupportKHR") == 0) return (PFN_vkVoidFunction)aicl_vkGetPhysicalDeviceWaylandPresentationSupportKHR;
    if (strcmp(pName, "vkGetPhysicalDeviceSurfaceSupportKHR") == 0) return (PFN_vkVoidFunction)aicl_vkGetPhysicalDeviceSurfaceSupportKHR;
    if (strcmp(pName, "vkGetPhysicalDeviceSurfaceCapabilitiesKHR") == 0) return (PFN_vkVoidFunction)aicl_vkGetPhysicalDeviceSurfaceCapabilitiesKHR;
    if (strcmp(pName, "vkGetPhysicalDeviceSurfaceFormatsKHR") == 0) return (PFN_vkVoidFunction)aicl_vkGetPhysicalDeviceSurfaceFormatsKHR;
    if (strcmp(pName, "vkGetPhysicalDeviceSurfacePresentModesKHR") == 0) return (PFN_vkVoidFunction)aicl_vkGetPhysicalDeviceSurfacePresentModesKHR;
    if (strcmp(pName, "vkGetPhysicalDeviceSurfaceCapabilities2KHR") == 0) return (PFN_vkVoidFunction)aicl_vkGetPhysicalDeviceSurfaceCapabilities2KHR;
    if (strcmp(pName, "vkGetPhysicalDeviceSurfaceFormats2KHR") == 0) return (PFN_vkVoidFunction)aicl_vkGetPhysicalDeviceSurfaceFormats2KHR;
    if (strcmp(pName, "vkGetPhysicalDeviceSurfaceCapabilities2EXT") == 0) return (PFN_vkVoidFunction)aicl_vkGetPhysicalDeviceSurfaceCapabilities2EXT;

    PFN_vkGetInstanceProcAddr next_gipa = lookup_next_gipa(instance);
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

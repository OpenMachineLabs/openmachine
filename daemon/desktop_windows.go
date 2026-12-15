package daemon

import (
	"errors"
	"fmt"
	img "image"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	createFactory = windows.NewLazySystemDLL("dxgi.dll").NewProc("CreateDXGIFactory1")
	createDevice  = windows.NewLazySystemDLL("d3d11.dll").NewProc("D3D11CreateDevice")
	iidFactory1   = windows.GUID{Data1: 0x770aae78, Data2: 0xf26f, Data3: 0x4dba, Data4: [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
	iidOutput1    = windows.GUID{Data1: 0x00cddea8, Data2: 0x939b, Data3: 0x4b83, Data4: [8]byte{0xa3, 0x40, 0xa6, 0x85, 0x22, 0x66, 0x66, 0xcc}}
	iidTexture2D  = windows.GUID{Data1: 0x6f15aaf2, Data2: 0xd208, Data3: 0x4e89, Data4: [8]byte{0x9a, 0xb4, 0x48, 0x95, 0x35, 0xd3, 0x4f, 0x9c}}
)

// DXGI and D3D11 COM interfaces. Method slots include inherited methods,
// starting with IUnknown (QueryInterface 0, AddRef 1, Release 2).
type dxObject struct{ vtable *uintptr }

//go:uintptrescapes
func (o *dxObject) call(slot int, args ...uintptr) uint32 {
	method := unsafe.Slice(o.vtable, slot+1)[slot]
	r, _, _ := syscall.SyscallN(method, append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return uint32(r)
}

func (o *dxObject) release() { o.call(2) }

func (o *dxObject) query(iid *windows.GUID) (*dxObject, error) {
	var result *dxObject
	if hr := o.call(0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&result))); hr != 0 {
		return nil, fmt.Errorf("QueryInterface %s: HRESULT %#x", iid, hr)
	}
	return result, nil
}

// Desktop Duplication supplies one BGRA surface per monitor. Each device
// must be created on the adapter driving that output, including on hybrid PCs.
func duplicateDesktop(bounds img.Rectangle) (*img.RGBA, error) {
	var factory *dxObject
	if hr, _, _ := createFactory.Call(uintptr(unsafe.Pointer(&iidFactory1)), uintptr(unsafe.Pointer(&factory))); hr != 0 {
		return nil, fmt.Errorf("CreateDXGIFactory1: HRESULT %#x", uint32(hr))
	}
	defer factory.release()
	pic := img.NewRGBA(bounds)
	var captured uintptr
	for i := uintptr(0); ; i++ {
		var adapter *dxObject
		hr := factory.call(12, i, uintptr(unsafe.Pointer(&adapter))) // EnumAdapters1
		if hr == uint32(windows.DXGI_ERROR_NOT_FOUND) {
			break
		}
		if hr != 0 {
			return nil, fmt.Errorf("EnumAdapters1: HRESULT %#x", hr)
		}
		defer adapter.release()
		for j := uintptr(0); ; j++ {
			var output *dxObject
			hr := adapter.call(7, j, uintptr(unsafe.Pointer(&output))) // EnumOutputs
			if hr == uint32(windows.DXGI_ERROR_NOT_FOUND) {
				break
			}
			if hr != 0 {
				return nil, fmt.Errorf("EnumOutputs: HRESULT %#x", hr)
			}
			defer output.release()
			var desc struct { // DXGI_OUTPUT_DESC
				name               [32]uint16
				rect               windows.Rect
				attached, rotation uint32
				monitor            uintptr
			}
			if hr := output.call(7, uintptr(unsafe.Pointer(&desc))); hr != 0 {
				return nil, fmt.Errorf("IDXGIOutput.GetDesc: HRESULT %#x", hr)
			}
			if desc.attached == 0 {
				continue
			}
			r := desc.rect
			area := img.Rect(int(r.Left), int(r.Top), int(r.Right), int(r.Bottom))
			if area.Empty() || !area.In(bounds) {
				return nil, errors.New("the display layout changed during capture")
			}
			if err := captureOutput(adapter, output, pic, area, desc.rotation); err != nil {
				return nil, fmt.Errorf("capturing %s: %w", windows.UTF16ToString(desc.name[:]), err)
			}
			captured++
		}
	}
	if count, _, _ := getSystemMetrics.Call(80); captured == 0 || captured != count { // SM_CMONITORS
		return nil, errors.New("could not capture every display")
	}
	return fromBGRA(pic), nil
}

func captureOutput(adapter, output *dxObject, pic *img.RGBA, area img.Rectangle, rotation uint32) error {
	out, err := output.query(&iidOutput1)
	if err != nil {
		return err
	}
	defer out.release()
	var device, context *dxObject
	const sdkVersion = 7
	hr, _, _ := createDevice.Call(uintptr(unsafe.Pointer(adapter)), 0, 0, 0, 0, 0, sdkVersion,
		uintptr(unsafe.Pointer(&device)), 0, uintptr(unsafe.Pointer(&context)))
	if hr != 0 {
		return fmt.Errorf("D3D11CreateDevice: HRESULT %#x", uint32(hr))
	}
	defer device.release()
	defer context.release()
	var dup *dxObject
	if hr := out.call(22, uintptr(unsafe.Pointer(device)), uintptr(unsafe.Pointer(&dup))); hr != 0 {
		return fmt.Errorf("DuplicateOutput: HRESULT %#x", hr)
	}
	defer dup.release()

	// A pointer-only update is not a desktop frame. Release it before
	// waiting again, without extending the deadline.
	var resource *dxObject
	deadline := time.Now().Add(time.Second)
	for {
		var info struct { // DXGI_OUTDUPL_FRAME_INFO
			lastPresent int64
			_           [40]byte
		}
		left := time.Until(deadline).Milliseconds()
		if left <= 0 {
			return errors.New("no new desktop frame within a second")
		}
		if hr := dup.call(8, uintptr(left), uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&resource))); hr != 0 {
			return fmt.Errorf("AcquireNextFrame: HRESULT %#x", hr)
		}
		if info.lastPresent != 0 {
			break
		}
		resource.release()
		dup.call(14) // ReleaseFrame
	}
	defer dup.call(14) // ReleaseFrame
	defer resource.release()
	texture, err := resource.query(&iidTexture2D)
	if err != nil {
		return err
	}
	defer texture.release()

	// Copy to a staging texture so the CPU can read it.
	var desc struct { // D3D11_TEXTURE2D_DESC
		width, height, levels, arraySize, format, samples, quality uint32
		usage, bind, access, misc                                  uint32
	}
	texture.call(10, uintptr(unsafe.Pointer(&desc)))                 // GetDesc
	desc.usage, desc.bind, desc.access, desc.misc = 3, 0, 0x20000, 0 // STAGING, CPU_ACCESS_READ
	var staging *dxObject
	if hr := device.call(5, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&staging))); hr != 0 {
		return fmt.Errorf("CreateTexture2D: HRESULT %#x", hr)
	}
	defer staging.release()
	context.call(47, uintptr(unsafe.Pointer(staging)), uintptr(unsafe.Pointer(texture))) // CopyResource
	var mapped struct {                                                                  // D3D11_MAPPED_SUBRESOURCE
		data              *byte
		pitch, depthPitch uint32
	}
	if hr := context.call(14, uintptr(unsafe.Pointer(staging)), 0, 1, 0, uintptr(unsafe.Pointer(&mapped))); hr != 0 {
		return fmt.Errorf("Map: HRESULT %#x", hr)
	}
	defer context.call(15, uintptr(unsafe.Pointer(staging)), 0) // Unmap

	// DXGI returns the unrotated surface, with possible padding on each row.
	w, h := int(desc.width), int(desc.height)
	dim := img.Pt(w, h)
	if rotation == 2 || rotation == 4 {
		dim = img.Pt(h, w)
	}
	if dim != area.Size() || rotation < 1 || rotation > 4 || int(mapped.pitch) < w*4 {
		return errors.New("the desktop frame does not match the display")
	}
	for y := 0; y < h; y++ {
		row := unsafe.Slice((*byte)(unsafe.Add(unsafe.Pointer(mapped.data), y*int(mapped.pitch))), w*4)
		if rotation == 1 {
			copy(pic.Pix[pic.PixOffset(area.Min.X, area.Min.Y+y):], row)
			continue
		}
		for x := 0; x < w; x++ {
			var dx, dy int
			switch rotation {
			case 2: // 90 degrees clockwise
				dx, dy = h-1-y, x
			case 3:
				dx, dy = w-1-x, h-1-y
			case 4:
				dx, dy = y, w-1-x
			}
			copy(pic.Pix[pic.PixOffset(area.Min.X+dx, area.Min.Y+dy):], row[x*4:x*4+4])
		}
	}
	return nil
}

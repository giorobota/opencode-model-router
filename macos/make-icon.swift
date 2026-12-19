import CoreGraphics
import Foundation
import ImageIO
import UniformTypeIdentifiers

enum IconError: Error {
    case invalidInput
    case couldNotRender(Int)
    case couldNotWrite(URL)
}

let args = CommandLine.arguments
guard args.count == 3,
      let source = CGImageSourceCreateWithURL(URL(fileURLWithPath: args[1]) as CFURL, nil),
      let artwork = CGImageSourceCreateImageAtIndex(source, 0, nil),
      artwork.width == 1024, artwork.height == 1024 else {
    throw IconError.invalidInput
}

let destination = URL(fileURLWithPath: args[2], isDirectory: true)
try FileManager.default.createDirectory(at: destination, withIntermediateDirectories: true)
let colorSpace = CGColorSpace(name: CGColorSpace.sRGB)!

for points in [16, 32, 128, 256, 512] {
    for scale in [1, 2] {
        let size = points * scale
        guard let context = CGContext(data: nil, width: size, height: size, bitsPerComponent: 8,
                                      bytesPerRow: 0, space: colorSpace,
                                      bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue) else {
            throw IconError.couldNotRender(size)
        }
        let side = CGFloat(size)
        let tile = CGRect(x: side * 0.06, y: side * 0.06, width: side * 0.88, height: side * 0.88)
        context.addPath(CGPath(roundedRect: tile, cornerWidth: side * 0.18,
                               cornerHeight: side * 0.18, transform: nil))
        context.clip()
        context.interpolationQuality = .high
        context.draw(artwork, in: tile)
        let suffix = scale == 2 ? "@2x" : ""
        let file = destination.appendingPathComponent("icon_\(points)x\(points)\(suffix).png")
        guard let image = context.makeImage(),
              let encoder = CGImageDestinationCreateWithURL(file as CFURL, UTType.png.identifier as CFString, 1, nil) else {
            throw IconError.couldNotWrite(file)
        }
        CGImageDestinationAddImage(encoder, image, nil)
        guard CGImageDestinationFinalize(encoder) else { throw IconError.couldNotWrite(file) }
    }
}

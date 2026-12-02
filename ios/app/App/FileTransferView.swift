import Foundation
import Photos
import SwiftUI
import UniformTypeIdentifiers
import UIKit

struct FileTransferView: View {
    @State private var enrollment = Keychain.get("file-transfer")
    @State private var items: [FileTransferItem] = []
    @State private var picker: Picker?
    @State private var showingPicker = false
    @State private var busy = false
    @State private var status = ""
    @State private var exportURL: URL?
    @State private var showingExport = false

    private enum Picker {
        case enrollment
        case file(String?)
    }

    private enum Destination: String {
        case files = "ios-local-files"
        case photos = "ios-photos"
    }

    private var receivableItems: [FileTransferItem] {
        items.filter { $0.sender == "agent" && $0.state == "ready" && $0.file != nil }
    }

    var body: some View {
        Form {
            if enrollment != nil {
                Button("Refresh") { refresh() }
                if !receivableItems.isEmpty {
                    Button {
                        receiveAll()
                    } label: {
                        HStack {
                            Text("Receive all")
                            Spacer()
                            Text("\(receivableItems.count)")
                                .foregroundStyle(.secondary)
                        }
                    }
                }
                if !vcorpPairing { Button("Send a file") { choose(.file(nil)) } }
                ForEach(items) { item in
                    VStack(alignment: .leading) {
                        if let job = item.job {
                            Text(verbatim: "VCorp · " + job).font(.caption).foregroundStyle(.secondary)
                        }
                        if let file = item.file {
                            Text(verbatim: file.name)
                            Text(verbatim: ByteCountFormatter.string(fromByteCount: file.size, countStyle: .file))
                                .font(.caption).foregroundStyle(.secondary)
                        }
                        if item.sender == "agent" && item.state == "ready" {
                            if let saved = receipt(for: item) {
                                Button("Confirm delivery") { receive(item, to: saved.destination) }
                                    .buttonStyle(.borderless)
                            } else if item.file?.isVideo == true {
                                Button("Save video to Photos") { receive(item, to: .photos) }
                                    .buttonStyle(.borderless)
                                Button("Save in Pinky") { receive(item, to: .files) }
                                    .buttonStyle(.borderless)
                            } else {
                                Button("Receive file") { receive(item, to: .files) }
                                    .buttonStyle(.borderless)
                            }
                        } else if item.sender == "phone" && item.state == "waiting" {
                            Button("Choose a file to send") { choose(.file(item.id)) }
                                .buttonStyle(.borderless)
                        } else {
                            Text(item.stateLabel).foregroundStyle(.secondary)
                        }
                        if item.state == "ready" || item.state == "waiting" {
                            Button("Cancel transfer", role: .destructive) { finish(item, action: "cancel") }
                                .buttonStyle(.borderless)
                        }
                    }
                }
                if exportURL != nil {
                    Button("Save a copy elsewhere") { showingExport = true }
                }
                Button("Forget file pairing", role: .destructive) {
                    Keychain.set("file-transfer", "")
                    enrollment = nil
                    items = []
                    exportURL = nil
                    status = ""
                }
            } else {
                Button("Import file pairing") { choose(.enrollment) }
            }
            if busy { ProgressView() }
            if !status.isEmpty { Text(verbatim: status).foregroundStyle(.secondary) }
        }
        .disabled(busy)
        .navigationTitle("File transfer")
        .fileImporter(isPresented: $showingPicker, allowedContentTypes: allowedTypes, allowsMultipleSelection: false) { result in
            let action = picker
            picker = nil
            switch result {
            case .success(let urls):
                if let url = urls.first { picked(url, action: action) }
            case .failure(let error):
                status = error.localizedDescription
            }
        } onCancellation: {
            picker = nil
        }
        .sheet(isPresented: $showingExport) {
            if let exportURL { FileTransferExport(url: exportURL) }
        }
        .task { if enrollment != nil { refresh() } }
    }

    private var allowedTypes: [UTType] {
        if case .enrollment = picker { return [.json] }
        return [.item]
    }

    private var vcorpPairing: Bool {
        guard let enrollment,
              let config = (try? JSONSerialization.jsonObject(with: Data(enrollment.utf8))) as? [String: Any]
        else { return false }
        return config["vcorp"] as? Bool == true
    }

    private func choose(_ action: Picker) {
        picker = action
        showingPicker = true
    }

    private func picked(_ url: URL, action: Picker?) {
        switch action {
        case .enrollment:
            work {
                let value = try await Task.detached {
                    let data = try FileTransferDisk.readSelection(url, limit: 16 << 10) { handle in
                        try handle.read(upToCount: (16 << 10) + 1) ?? Data()
                    }
                    return String(decoding: data, as: UTF8.self)
                }.value
                let list: [FileTransferItem] = try await FileTransferAPI.call(value, "list")
                guard Keychain.set("file-transfer", value) else { throw CocoaError(.fileWriteUnknown) }
                enrollment = value
                items = list
            }
        case .file(let transfer):
            guard let enrollment else { return }
            work {
                let stage = try await Task.detached { try FileTransferDisk.stage(url) }.value
                defer { try? FileManager.default.removeItem(at: stage) }
                let id: String
                if let transfer {
                    id = transfer
                } else {
                    let item: FileTransferItem = try await FileTransferAPI.call(enrollment, "new")
                    id = item.id
                }
                let _: FileTransferItem = try await FileTransferAPI.call(enrollment, "upload", id: id, path: stage, name: url.lastPathComponent)
                items = try await FileTransferAPI.call(enrollment, "list")
            }
        case nil:
            break
        }
    }

    private func refresh() {
        guard let enrollment, !busy else { return }
        work { items = try await FileTransferAPI.call(enrollment, "list") }
    }

    private func finish(_ item: FileTransferItem, action: String) {
        guard let enrollment else { return }
        work {
            let _: FileTransferItem = try await FileTransferAPI.call(enrollment, action, id: item.id)
            items = try await FileTransferAPI.call(enrollment, "list")
        }
    }

    private func receipt(for item: FileTransferItem) -> (name: String, destination: Destination)? {
        let defaults = UserDefaults.standard
        if let saved = defaults.dictionary(forKey: item.receiptKey),
           let name = saved["name"] as? String,
           let location = saved["location"] as? String,
           let destination = Destination(rawValue: location) {
            return (name, destination)
        }
        if let name = defaults.string(forKey: item.receiptKey) {
            return (name, .files)
        }
        return nil
    }

    private func defaultDestination(for item: FileTransferItem) -> Destination {
        if let saved = receipt(for: item) { return saved.destination }
        return item.file?.isVideo == true ? .photos : .files
    }

    private func receive(_ item: FileTransferItem, to destination: Destination) {
        guard let enrollment else { return }
        work {
            try await receiveOne(item, to: destination, enrollment: enrollment)
            items = try await FileTransferAPI.call(enrollment, "list")
        }
    }

    private func receiveAll() {
        guard let enrollment else { return }
        let pending = receivableItems
        guard !pending.isEmpty else { return }
        work {
            var completed = 0
            do {
                for (index, item) in pending.enumerated() {
                    if let name = item.file?.name {
                        status = "\(index + 1)/\(pending.count) · \(name)"
                    }
                    try await receiveOne(item, to: defaultDestination(for: item), enrollment: enrollment)
                    completed += 1
                }
                status = ""
                items = try await FileTransferAPI.call(enrollment, "list")
            } catch {
                if completed > 0,
                   let refreshed: [FileTransferItem] = try? await FileTransferAPI.call(enrollment, "list") {
                    items = refreshed
                }
                throw error
            }
        }
    }

    private func receiveOne(_ item: FileTransferItem, to destination: Destination, enrollment: String) async throws {
        guard let file = item.file else { return }
        let savedName: String
        if let saved = receipt(for: item) {
            guard saved.destination == destination else { throw CocoaError(.fileWriteUnknown) }
            savedName = saved.name
        } else {
            if destination == .photos {
                guard file.isVideo else { throw CocoaError(.fileReadCorruptFile) }
                guard await PHPhotoLibrary.requestAuthorization(for: .addOnly) == .authorized else {
                    throw FileTransferPhotosError.permissionDenied
                }
            }
            let directory = FileTransferDisk.temporary()
            try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false)
            defer { try? FileManager.default.removeItem(at: directory) }
            let stage = directory.appendingPathComponent(file.name)
            let verified: FileTransferItem.File = try await FileTransferAPI.call(enrollment, "download", id: item.id, path: stage)
            guard verified == file else { throw CocoaError(.fileReadCorruptFile) }
            switch destination {
            case .files:
                savedName = try FileTransferDisk.publish(stage, name: verified.name).lastPathComponent
            case .photos:
                try await PHPhotoLibrary.shared().performChanges {
                    PHAssetCreationRequest.forAsset().addResource(with: .video, fileURL: stage, options: nil)
                }
                savedName = verified.name
            }
            UserDefaults.standard.set(
                ["name": savedName, "location": destination.rawValue], forKey: item.receiptKey
            )
        }
        exportURL = destination == .files ? URL.documentsDirectory.appendingPathComponent(savedName) : nil
        let _: FileTransferItem = try await FileTransferAPI.call(
            enrollment, "ack", id: item.id, location: destination.rawValue, name: savedName
        )
        UserDefaults.standard.removeObject(forKey: item.receiptKey)
    }

    private func work(_ op: @escaping @MainActor () async throws -> Void) {
        guard !busy else { return }
        busy = true
        status = ""
        Task { @MainActor in
            defer { busy = false }
            do { try await op() }
            catch { status = error.localizedDescription }
        }
    }
}

private struct FileTransferItem: Decodable, Identifiable, Sendable {
    struct File: Decodable, Equatable, Sendable {
        let name: String
        let size: Int64
        let sha256: String

        var isVideo: Bool {
            let ext = (name as NSString).pathExtension
            return UTType(filenameExtension: ext)?.conforms(to: .movie) == true
        }
    }

    let id: String
    let sender: String
    let state: String
    let job: String?
    let file: File?

    var receiptKey: String { "file-transfer.receipt." + id }

    var stateLabel: LocalizedStringKey {
        switch state {
        case "ready": "Ready for Agent"
        case "waiting": "Waiting for a file"
        case "delivered": "Delivered"
        case "cancelled": "Cancelled"
        default: "File unavailable"
        }
    }
}

private enum FileTransferPhotosError: LocalizedError {
    case permissionDenied

    var errorDescription: String? {
        String(localized: "Allow Pinky to add to Photos in Settings, then try again.")
    }
}

private enum FileTransferAPI {
    private struct Reply<T: Decodable>: Decodable {
        let result: T?
        let error: String?
    }

    private struct Failure: LocalizedError {
        let errorDescription: String?
    }

    static func call<T: Decodable & Sendable>(_ enrollment: String, _ op: String, id: String = "",
                                              path: URL? = nil, location: String = "", name: String = "") async throws -> T {
        try await Task.detached {
            let config = try JSONSerialization.jsonObject(with: Data(enrollment.utf8))
            let json = try JSONSerialization.data(withJSONObject: [
                "enrollment": config, "op": op, "id": id, "path": path?.path ?? location, "name": name,
            ])
            let response = PinkyCore.files(String(decoding: json, as: UTF8.self))
            let reply = try JSONDecoder().decode(Reply<T>.self, from: Data(response.utf8))
            guard let result = reply.result else { throw Failure(errorDescription: reply.error) }
            return result
        }.value
    }
}

private enum FileTransferDisk {
    static func temporary() -> URL {
        FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
    }

    static func readSelection<T>(_ source: URL, limit: Int, read: (FileHandle) throws -> T) throws -> T {
        let scoped = source.startAccessingSecurityScopedResource()
        defer { if scoped { source.stopAccessingSecurityScopedResource() } }
        var coordinationError: NSError?
        var result: Result<T, Error>?
        NSFileCoordinator().coordinate(readingItemAt: source, options: [.withoutChanges], error: &coordinationError) { url in
            result = Result {
                let values = try url.resourceValues(forKeys: [.isRegularFileKey, .fileSizeKey])
                guard values.isRegularFile == true, let size = values.fileSize, size <= limit else {
                    throw CocoaError(.fileReadTooLarge)
                }
                let handle = try FileHandle(forReadingFrom: url)
                defer { try? handle.close() }
                return try read(handle)
            }
        }
        if let coordinationError { throw coordinationError }
        guard let result else { throw CocoaError(.fileReadUnknown) }
        return try result.get()
    }

    static func stage(_ source: URL) throws -> URL {
        let dest = temporary()
        let limit = 1 << 30
        do {
            try readSelection(source, limit: limit) { input in
                guard FileManager.default.createFile(atPath: dest.path, contents: nil) else {
                    throw CocoaError(.fileWriteUnknown)
                }
                let output = try FileHandle(forWritingTo: dest)
                defer { try? output.close() }
                var size = 0
                while let b = try input.read(upToCount: 1 << 20), !b.isEmpty {
                    size += b.count
                    guard size <= limit else { throw CocoaError(.fileReadTooLarge) }
                    try output.write(contentsOf: b)
                }
            }
        } catch {
            try? FileManager.default.removeItem(at: dest)
            throw error
        }
        return dest
    }

    static func publish(_ stage: URL, name: String) throws -> URL {
        let dir = URL.documentsDirectory
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let ext = (name as NSString).pathExtension
        let stem = (name as NSString).deletingPathExtension
        for i in 0..<1000 {
            let named = i == 0 ? name : "\(stem) (\(i))" + (ext.isEmpty ? "" : ".\(ext)")
            let dest = dir.appendingPathComponent(named)
            do {
                try FileManager.default.moveItem(at: stage, to: dest)
                return dest
            } catch CocoaError.fileWriteFileExists {
                continue
            }
        }
        throw CocoaError(.fileWriteFileExists)
    }
}

private struct FileTransferExport: UIViewControllerRepresentable {
    let url: URL
    func makeUIViewController(context: Context) -> UIDocumentPickerViewController {
        UIDocumentPickerViewController(forExporting: [url], asCopy: true)
    }
    func updateUIViewController(_ controller: UIDocumentPickerViewController, context: Context) {}
}

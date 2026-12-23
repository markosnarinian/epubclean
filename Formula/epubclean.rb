class Epubclean < Formula
  desc "Check EPUB books for risky content and rebuild them from safe parts"
  homepage "https://github.com/markosnarinian/epubclean"
  url "https://github.com/markosnarinian/epubclean/archive/refs/tags/v0.1.1.tar.gz"
  sha256 "1b31b1c6634936f719f84e0ff3dfcac2230d8c637266c44769a21656201d4211"
  license "MIT"
  head "https://github.com/markosnarinian/epubclean.git", branch: "main"

  depends_on "go" => :build

  def install
    system "go", "build", *std_go_args(ldflags: "-s -w -X main.version=#{version}")
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/epubclean --version")
    (testpath/"notabook.epub").write "%PDF-1.4 not a book"
    output = shell_output("#{bin}/epubclean --dry-run #{testpath}/notabook.epub 2>&1", 3)
    assert_match "is not an EPUB", output
  end
end
